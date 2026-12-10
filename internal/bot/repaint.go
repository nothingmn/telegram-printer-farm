package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// The two clocks a repaint keeps.
const (
	// RepaintInterval is the least time between two repaints of one chat. It is
	// Telegram's own guidance — about one message a second in a chat — and the
	// board is never the reason a chat's limit is refused: a print reporting every
	// two seconds, six chats and a farm of ten printers all fold into this.
	RepaintInterval = 5 * time.Second

	// RepaintScan is how often the readings are compared. A printing printer
	// publishes a burst every two seconds and the screens round to whole percent
	// and whole minutes, so a scan this often finds every change a person could
	// see and asks no host call to do it.
	RepaintScan = 10 * time.Second
)

// RepaintOptions is how a Repainter is built.
type RepaintOptions struct {
	// Board is the one message per chat, and Farm the readings behind it. Both
	// are required: a repainter with nothing to draw or nowhere to draw it is
	// not built at all.
	Board *Board
	Farm  Printers
	// Guard decides which verbs a printer's state accepts.
	Guard *Guard
	// Control answers whether this module may operate a printer, and may be nil.
	Control *Control
	// Outstanding is what this process remembers about the verbs it has sent and the
	// readings it took: the wait a card carries and whether a printer looks wedged. It
	// is the same memory the handlers write, and nil is a repainter that watches
	// nothing.
	Outstanding *Outstanding
	// Store is the module's own document, where a chat's alert volume and its
	// mutes live. It may be nil, and then a repainted alerts screen shows this
	// chat's defaults.
	Store *store.Store
	// FarmName is what the fleet screen calls this farm.
	FarmName string
	// Interval and Scan take the constants above when zero.
	Interval time.Duration
	Scan     time.Duration
	// Now is the clock. Nil takes time.Now.
	Now func() time.Time
	// Logf takes one line per failure, and nil logs nothing.
	Logf func(format string, args ...any)
}

// Repainter repaints the screen a chat already holds when what it shows changes.
//
// # Why the board could not stay where it was
//
// Every screen used to be painted from a handler, so the only thing that could
// change a message was somebody pressing something on it. A card that was open
// while a print ran froze at the numbers it was opened with; a card whose verb had
// been sent still showed [Pause] after [Resume] had become the truth, and the
// operator had to press the stale button before it redrew. The reading was never
// wrong — the message was just never asked again.
//
// # What marks a printer dirty
//
// Two lanes, because the platform publishes two: the durable event lane (a print
// starting, settling, a printer needing a person, a record changing) marks the
// printer its frame is about, immediately; and the telemetry lane is read every
// RepaintScan, where each printer's reading is compared with the one the screens
// last drew and the ones that moved are marked. Marks are free and idempotent —
// they take a lock, add to a count and poke a channel — so a subscription callback
// can make one without stalling the stream.
//
// # What a repaint costs
//
// A chat is painted at most once a second, and a paint whose text and keys are
// byte-identical to what the message already shows is skipped by the board before
// any call is made. Both together are the answer to "progress moving every two
// seconds must not become an edit storm": the second is what makes the common case
// free, and the first is the ceiling when it is not.
//
// # Where it runs
//
// Painting is a builder handed to the send queue, so the host reads a card needs
// happen on the queue's goroutine and never on the poll's or on a subscription
// callback's. This type only decides *when* to ask and *which* chats.
type Repainter struct {
	board       *Board
	farm        Printers
	guard       *Guard
	control     *Control
	outstanding *Outstanding
	store       *store.Store
	farmName    string
	interval    time.Duration
	scan        time.Duration
	now         func() time.Time
	logf        func(format string, args ...any)

	wake chan struct{}

	mu        sync.Mutex
	dirty     map[int64]uint64
	painted   map[int64]uint64
	at        map[int64]time.Time
	known     map[string]string
	baselined bool
	repaints  int
}

// NewRepainter builds the repainter. A nil board or farm gives nil, which every
// method answers safely: a module with the bot half off has no screens to keep.
func NewRepainter(options RepaintOptions) *Repainter {
	if options.Board == nil || options.Farm == nil {
		return nil
	}

	if options.Interval <= 0 {
		options.Interval = RepaintInterval
	}

	if options.Scan <= 0 {
		options.Scan = RepaintScan
	}

	if options.Now == nil {
		options.Now = time.Now
	}

	if options.Logf == nil {
		options.Logf = func(string, ...any) {}
	}

	return &Repainter{
		board:       options.Board,
		farm:        options.Farm,
		guard:       options.Guard,
		control:     options.Control,
		outstanding: options.Outstanding,
		store:       options.Store,
		farmName:    options.FarmName,
		interval:    options.Interval,
		scan:        options.Scan,
		now:         options.Now,
		logf:        options.Logf,
		wake:        make(chan struct{}, 1),
		dirty:       map[int64]uint64{},
		painted:     map[int64]uint64{},
		at:          map[int64]time.Time{},
		known:       map[string]string{},
	}
}

// Mark says that these printers have changed, so every chat whose current screen
// draws one of them is repainted.
//
// It never paints and never waits: the caller is a subscription callback or the
// scanner, and a repaint that happened here would be an edit made on the event
// stream's goroutine. Nothing is marked when no chat holds a screen at all, which
// is the ordinary case for a farm nobody has opened.
func (r *Repainter) Mark(deviceIDs ...string) {
	if r == nil || len(deviceIDs) == 0 {
		return
	}

	views := r.board.Views()
	if len(views) == 0 {
		return
	}

	marked := false

	r.mu.Lock()

	for _, view := range views {
		if !shows(view, deviceIDs) {
			continue
		}

		r.dirty[view.ChatID]++
		marked = true
	}

	r.mu.Unlock()

	if marked {
		r.poke()
	}
}

// shows reports whether one chat's screen draws a printer that has just changed: a
// card of that printer, the fleet board, whose every line is one of them, or the
// alerts screen, which groups the whole farm by what wants a person.
//
// The alerts screen is on this list because the two things it is for arrive as
// durable frames about one printer — an issue list that grows a dialog, and a record
// that says the session ended — and a screen somebody is looking at that still said
// "nothing needs you" after a machine stopped and asked for help would be worse than
// no screen at all.
//
// Every other screen is a moment somebody asked for — a stop confirmation, the
// prints that ended, the people list, the help — and is not redrawn from a
// reading. A card whose printer has left the farm is redrawn too: it is a card of
// something that is no longer there, and the screen for that is the one the bot
// already has for a button from Tuesday.
func shows(view store.View, deviceIDs []string) bool {
	switch view.Screen {
	case store.ScreenCard:
		for _, id := range deviceIDs {
			if view.Device == id {
				return true
			}
		}
	case store.ScreenFleet, store.ScreenAlerts:
		return true
	}

	return false
}

// Run paints the chats that are due until ctx ends.
//
// It takes one chat at a time and never waits on the edit: the builder is handed
// to the send queue, which owns the waiting and the per-chat interval. A slow
// Telegram is a slow queue, not a stalled repainter.
func (r *Repainter) Run(ctx context.Context) {
	if r == nil {
		return
	}

	for {
		if ctx.Err() != nil {
			return
		}

		now := r.now()
		if r.paintDue(now) > 0 {
			continue
		}

		var (
			timer *time.Timer
			ready <-chan time.Time
		)

		if wait := r.nextWait(now); wait > 0 {
			timer = time.NewTimer(wait)
			ready = timer.C
		}

		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}

			return
		case <-r.wake:
		case <-ready:
		}

		if timer != nil {
			timer.Stop()
		}
	}
}

// Follow compares the readings on an interval and marks what moved, until ctx
// ends. It is the telemetry lane reaching the board.
//
// The first comparison after the fleet has been read is a baseline and marks
// everything: a board that was open when the process restarted is showing what it
// showed before, and one repaint per open chat is the cheapest repair there is —
// and the board skips it entirely when the screen is unchanged.
func (r *Repainter) Follow(ctx context.Context) {
	if r == nil {
		return
	}

	ticker := time.NewTicker(r.scan)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		if moved := r.scanOnce(); len(moved) > 0 {
			r.Mark(moved...)
		}
	}
}

// scanOnce compares every printer's reading with the one last drawn, and answers
// the ones whose screen would now say something else.
//
// It writes down what each printer is printing before it compares, because the line
// it is about to draw may be made of that memory: a printer that has just dropped
// into BUSY has no job on it now, and the only thing that says which print it is
// standing between is the row the last reading left behind.
func (r *Repainter) scanOnce() []string {
	snapshots := r.farm.Snapshots()

	r.keepMemory(snapshots)

	recall := r.recall()
	at := r.now()

	r.mu.Lock()
	defer r.mu.Unlock()

	next := make(map[string]string, len(snapshots))
	moved := make([]string, 0, len(snapshots))

	for _, snapshot := range snapshots {
		row, _ := remember(recall, snapshot.ID)
		held := readingFingerprint(snapshot, row, at)

		// The wait line and the Reset key are decisions this process makes from its
		// own memory, and both change without the reading changing: a wait expires,
		// and a print that has stood still for a minute becomes one this card will
		// offer a way out of. The scan is what records the reading they are judged
		// against, and the fingerprint carries the answer so a repaint follows it.
		if r.outstanding != nil {
			facts := r.outstanding.Facts(snapshot, at)
			held += fmt.Sprintf("|%s|%t", facts.Wait, facts.Stuck)
		}

		next[snapshot.ID] = held

		before, known := r.known[snapshot.ID]
		if !r.baselined || !known || before != held {
			moved = append(moved, snapshot.ID)
		}
	}

	if r.baselined {
		// A printer that is not in this reading has left the farm. Its card is
		// one of a machine that is gone, and that is a change too.
		for id := range r.known {
			if _, still := next[id]; !still {
				moved = append(moved, id)
			}
		}
	}

	r.known = next

	// Until something has actually been read the fleet is empty, and an empty
	// fleet is not "every printer has gone": it is a start that has not read yet.
	if len(snapshots) > 0 {
		r.baselined = true
	}

	return moved
}

// errNothingRemembered reports a reading that leaves every row as it was, so the
// store writes nothing. It never reaches a caller.
var errNothingRemembered = errors.New("bot: this reading leaves the memory as it was")

// keepMemory writes down what each printer is printing, so that a state word with no
// job behind it can say which print the machine is standing between — and still say
// it after a restart, which is the whole reason it is in the store rather than in a
// field.
//
// The rows are worked out inside the store's own update, against the document as it
// stands at that moment. A dialog answer recording what this module itself asked for
// is written the same way, and a read-then-write would drop the one when the other
// landed between them. A reading that changes no row returns errNothingRemembered,
// which the store answers by touching neither the file nor the document: this runs
// every scan, and a document rewritten every ten seconds for a line that had not
// moved is a cost with nothing behind it.
func (r *Repainter) keepMemory(snapshots []printer.Snapshot) {
	if r.store == nil || len(snapshots) == 0 {
		return
	}

	at := r.now().UTC()

	err := r.store.Update(func(doc *store.Document) error {
		next, changed := memories(snapshots, doc.Memory, at)
		if !changed {
			return errNothingRemembered
		}

		doc.SetMemory(next)

		return nil
	})
	if err != nil && !errors.Is(err, errNothingRemembered) {
		r.logf("what this module remembers about the fleet was not saved: %v", err)
	}
}

// recall is the memory this repainter's screens draw from, and nil for an instance
// the operator granted no writable directory.
func (r *Repainter) recall() Recall {
	if r.store == nil {
		return nil
	}

	return recallOf(r.store.Doc())
}

// paintDue paints every chat that is due at one moment, and answers how many it
// took. It is what Run calls, and it is separate so a test can paint without a
// clock.
func (r *Repainter) paintDue(now time.Time) int {
	painted := 0

	for {
		chatID, ok := r.take(now)
		if !ok {
			return painted
		}

		// A chat this bot no longer speaks in is left alone: a removal drops the
		// chat, and a screen it left behind must not keep being rewritten for somebody
		// who is no longer admitted.
		if r.store != nil && !r.store.Doc().SpeaksIn(chatID) {
			continue
		}

		if err := r.board.Paint(chatID, func(ctx context.Context) (Page, error) {
			return r.page(ctx, chatID)
		}); err != nil {
			r.logf("the board in chat %d could not be repainted: %v", chatID, err)
		}

		r.mu.Lock()
		r.repaints++
		r.mu.Unlock()

		painted++
	}
}

// take answers one chat whose screen has changed since it was last painted and may
// be painted now, and records that it has been taken. A mark that arrives while
// that paint is running is a newer generation and earns the next one.
func (r *Repainter) take(now time.Time) (int64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for chatID, generation := range r.dirty {
		if generation <= r.painted[chatID] {
			continue
		}

		if now.Before(r.at[chatID].Add(r.interval)) {
			continue
		}

		r.painted[chatID] = generation
		r.at[chatID] = now

		return chatID, true
	}

	return 0, false
}

// nextWait answers how long until the next chat may be painted, and zero when
// nothing is waiting: a mark is the only thing that can wake it then.
func (r *Repainter) nextWait(now time.Time) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()

	var wait time.Duration

	for chatID, generation := range r.dirty {
		if generation <= r.painted[chatID] {
			continue
		}

		ready := r.at[chatID].Add(r.interval)
		if !now.Before(ready) {
			return 0
		}

		if held := ready.Sub(now); wait == 0 || held < wait {
			wait = held
		}
	}

	return wait
}

// Repaints is how many paints this process has taken since it started.
func (r *Repainter) Repaints() int {
	if r == nil {
		return 0
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	return r.repaints
}

// page builds the screen one chat is already on, from the readings as they stand.
//
// It runs on the send queue's goroutine, so the record read a card needs happens
// there. A printer that has left the farm is the screen the bot already has for a
// button from Tuesday. A chat on any other screen is nothing to paint, and a fleet
// nobody has read yet is not a fleet that has gone: both answer ErrNoPaint.
func (r *Repainter) page(ctx context.Context, chatID int64) (Page, error) {
	held, known := r.board.View(chatID)
	if !known || held.MessageID == 0 || held.Screen == "" {
		return Page{}, ErrNoPaint
	}

	snapshots := r.farm.Snapshots()
	if len(snapshots) == 0 {
		return Page{}, ErrNoPaint
	}

	switch held.Screen {
	case store.ScreenCard:
		snapshot, seen := find(held.Device, snapshots)
		if !seen {
			return gonePage(r.farmName), nil
		}

		device, err := r.farm.Record(ctx, snapshot.ID)
		if err != nil {
			return Page{}, fmt.Errorf("read printer %s: %w", snapshot.ID, err)
		}

		controls := Controls{}
		if r.control != nil {
			controls = r.control.Of(ctx, snapshot.ID)
		}

		at := r.now()

		facts := Facts{}
		if r.outstanding != nil {
			facts = r.outstanding.Facts(snapshot, at)
		}

		return CardPage(snapshot, device, r.guard, controls, at, r.recall(), facts), nil

	case store.ScreenFleet:
		return FleetPage(r.farmName, snapshots, r.now(), r.recall()), nil

	case store.ScreenAlerts:
		doc := store.Document{}
		if r.store != nil {
			doc = r.store.Doc()
		}

		return AlertsPage(r.farmName, snapshots, doc.Volume(chatID),
			func(deviceID string) bool { return doc.Muted(chatID, deviceID) }), nil
	}

	return Page{}, ErrNoPaint
}

// poke wakes the painter without waiting behind one already awake.
func (r *Repainter) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// readingFingerprint is what the screens would say about one printer, at the
// precision they say it in: whole percent, whole minutes, whole degrees, a tenth
// of a millimetre.
//
// It is deliberately coarser than the reading. A progress that moves from 47.1 to
// 47.4 percent is a change no screen shows, so repainting for it would be a host
// call and an edit for a picture that did not move; and it is deliberately wider
// than any single screen, so a field the fleet line ignores and the card shows is
// still a reason to repaint.
//
// memory is the row this module remembers for the printer, and it is here because
// the line a state word is followed by may be made of it: a job that has just
// stopped is drawn as "last print FILE at 62%, seen 2m ago", which changes when the
// remembered percent changes and when a minute passes over its age. at is the moment
// the comparison is made, so those minutes are counted from the same clock the words
// are.
func readingFingerprint(snapshot printer.Snapshot, memory store.Memory, at time.Time) string {
	var held strings.Builder

	word := snapshot.Word()

	fmt.Fprintf(&held, "%s|%s|%t|%t|%t|%s/%t|", snapshot.ID, snapshot.Name,
		snapshot.Connected, snapshot.Retired, snapshot.Stale, word.Value, word.Known)

	fmt.Fprintf(&held, "%s/%t|%s/%t|%t|", snapshot.Job.Display.Value, snapshot.Job.Display.Known,
		snapshot.Job.Path.Value, snapshot.Job.Path.Known, snapshot.Job.Live)

	if snapshot.Job.Progress.Known {
		fmt.Fprintf(&held, "%.0f|", snapshot.Job.Progress.Value)
	} else {
		held.WriteString("|")
	}

	if snapshot.Job.Remaining.Known {
		fmt.Fprintf(&held, "%d|", int(snapshot.Job.Remaining.Value.Round(time.Minute)/time.Minute))
	} else {
		held.WriteString("|")
	}

	fmt.Fprintf(&held, "%s/%t|%.0f/%t|%.0f/%t|%.1f/%t|",
		snapshot.Material.Value, snapshot.Material.Known,
		snapshot.Nozzle.Now.Value, snapshot.Nozzle.Now.Known,
		snapshot.Bed.Now.Value, snapshot.Bed.Now.Known,
		snapshot.AxisZ.Value, snapshot.AxisZ.Known)

	// The issue list is what the alerts screen groups the farm by, and a reason or a
	// machine's own wording appearing is a change that screen draws. It arrives on
	// the record read rather than on the telemetry lane, which is why it is compared
	// here as well as marked from the durable frames.
	for _, issue := range snapshot.Issues {
		fmt.Fprintf(&held, "%s/%s/%s|", issue.Reason, issue.Severity, issue.Detail)
	}

	// How long ago is only drawn for a printer that is not reporting or has
	// finished, so it is only a reason to repaint there — and then in minutes,
	// which is what the words say.
	if snapshot.Stale || !snapshot.Connected || snapshot.Terminal() {
		fmt.Fprintf(&held, "%d", int(snapshot.Age.Round(time.Minute)/time.Minute))
	}

	// The remembered print, at the precision its words carry: the file, the whole
	// percent, and the two ages a line draws in minutes. A remembered print the age
	// has taken off the line still counts as a difference, because its going is a
	// change the screen makes.
	fmt.Fprintf(&held, "|%s|", memory.File)

	if memory.Progress != nil {
		fmt.Fprintf(&held, "%.0f|", *memory.Progress)
	} else {
		held.WriteString("|")
	}

	fmt.Fprintf(&held, "%d|%d", minutesAgo(memory.SeenAt, at), minutesAgo(memory.AskedFilament, at))

	return held.String()
}

// minutesAgo is how many minutes before at one moment was, and zero for a moment the
// module never recorded. It is what a fingerprint compares, so that a line whose age
// has just crossed a minute is a change and a line two seconds older is not.
func minutesAgo(at, now time.Time) int {
	if at.IsZero() {
		return 0
	}

	return int(now.Sub(at).Round(time.Minute) / time.Minute)
}
