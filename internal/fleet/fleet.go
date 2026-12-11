// Package fleet reads the printers and derives the one transition no event
// carries.
//
// # What the platform already publishes, and what it does not
//
// A print beginning and a print ending are durable events the host pushes to a
// module, once per print, with a resumable cursor (internal/events follows them).
// Deriving those from a poll would be this module inventing a fact the platform
// published properly — and worse, it would announce a print the first time a poll
// saw it, which is not the same thing as a print starting.
//
// What no event carries is a printer that simply stopped answering with a job on
// the bed: the host dates nothing, telemetry is conflated and at-most-once, and a
// machine switched off mid-print publishes nothing at all. That fact is a
// function of the readings' age, so it is derived here, purely: Derive takes the
// readings a caller held and the readings it has, and answers contact going and
// contact coming back. No clock, no socket, no device.
//
// # A restart is a baseline, not a transition
//
// The first reading of a printer produces nothing, however finished, however
// printing. A module that starts while a print is running must not announce that
// the printer went quiet a second later: the first comparison is a baseline, and
// the same rule covers a printer added to the farm later.
//
// # A terminal word suppresses the quiet
//
// FINISHED is a fact no later reading can retract, so a finished printer that has
// gone silent has nothing new to say and is not "lost contact". Announcing it
// would flap every time the staleness horizon crossed, which is the defect this
// rule exists for.
//
// # This package does not speak
//
// It decides what changed and hands it to a sink; internal/notify decides what a
// chat hears, and it hears nothing from here. A printer that merely went quiet is
// shown on the board as "not reporting" and is never a message: a printer switched
// off overnight is not an alert.
package fleet

import (
	"context"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
)

// DefaultTick is how often the feed's readings are compared when a caller names no
// interval.
//
// It is well under printer.StaleAfter so that a printer going quiet is noticed
// within the horizon that made it "quiet", and it costs one map copy of the fleet:
// no host call, no allocation per printer beyond the snapshot.
const DefaultTick = 5 * time.Second

// Kind is what changed about one printer.
type Kind string

// The transitions this package derives. A kind is a word a log line switches on,
// so the list is closed and short.
const (
	// Lost is contact with a printer: the host's Connected went false, or its
	// readings aged past the staleness horizon. It is not an alert.
	Lost Kind = "lost"
	// Regained is contact coming back after a Lost.
	Regained Kind = "regained"
)

// String is the kind as a log line spells it.
func (k Kind) String() string { return string(k) }

// Event is one transition, with the reading it was derived from.
type Event struct {
	// Kind is what changed.
	Kind Kind
	// DeviceID and Name are the printer, as the host names it.
	DeviceID string
	Name     string
	// At is when the transition was noticed, not when the printer caused it: the
	// platform dates nothing.
	At time.Time
	// Reading is the snapshot the event was derived from, so a caller renders the
	// numbers without asking the feed again and getting a later answer.
	Reading printer.Snapshot
}

// Derive answers what changed between the readings a caller held and the readings
// it has.
//
// previous is what the caller held, keyed by device id; next is what it read. A
// printer with no entry in previous is a baseline and produces nothing. A printer
// that was in previous and is not in next has left the farm — retired or removed —
// and produces nothing either: it is not offline, it is gone.
func Derive(previous map[string]printer.Snapshot, next []printer.Snapshot, at time.Time) []Event {
	var events []Event

	for _, snapshot := range next {
		before, seen := previous[snapshot.ID]
		if !seen {
			continue
		}

		if kind, changed := contact(before, snapshot); changed {
			events = append(events, Event{
				Kind:     kind,
				DeviceID: snapshot.ID,
				Name:     snapshot.Name,
				At:       at,
				Reading:  snapshot,
			})
		}
	}

	return events
}

// contact reads contact going and coming back from the two fields the host
// actually keeps for it. A terminal word suppresses it: see the package comment.
func contact(before, after printer.Snapshot) (Kind, bool) {
	switch {
	case before.Connected && !after.Connected:
		// Contact lost is contact lost, whatever the machine's last word was. This used to be
		// suppressed for a printer that had finished or been stopped, on the reasoning that a
		// print ending is not an alert — but the operator unplugged a stopped printer and heard
		// nothing for two minutes, then a "reporting again" with no absence in front of it. The
		// session closing is a fact about the machine being there, not about the print.
		return Lost, true
	case before.Connected && after.Connected && !before.Stale && after.Stale:
		// A connected printer whose readings stop moving is the idle case: a finished machine
		// publishes nothing, and calling that "not reporting" every time a print ends is the
		// noise the old rule was written to prevent.
		if !after.Terminal() {
			return Lost, true
		}
	case !before.Connected && after.Connected:
		return Regained, true
	}

	return "", false
}

// Sink takes the events of one tick.
//
// It is called on the goroutine that ticks, so it must not block: a sink that
// waited on a network call would hold up the comparison of the next tick. Logging
// is what belongs here.
type Sink func([]Event)

// Watcher compares the feed's readings on an interval and hands what changed to a
// sink.
type Watcher struct {
	feed  *printer.Feed
	every time.Duration
	sink  Sink
	now   func() time.Time

	mu       sync.Mutex
	previous map[string]printer.Snapshot
	counts   map[Kind]int
	ticks    int
}

// NewWatcher compares a feed on an interval. A sink may be nil, which counts the
// transitions and reports nothing — what a test and a bot-less module do.
func NewWatcher(feed *printer.Feed, every time.Duration, sink Sink) *Watcher {
	if every <= 0 {
		every = DefaultTick
	}

	return &Watcher{
		feed:     feed,
		every:    every,
		sink:     sink,
		now:      time.Now,
		previous: map[string]printer.Snapshot{},
		counts:   map[Kind]int{},
	}
}

// Run compares the readings until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	ticker := time.NewTicker(w.every)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		if events := w.Tick(); len(events) > 0 && w.sink != nil {
			w.sink(events)
		}
	}
}

// Tick makes one comparison and answers what changed. It is what Run calls, and it
// is exported so that a test can compare two readings without a clock.
func (w *Watcher) Tick() []Event {
	snapshots := w.feed.Snapshots()

	w.mu.Lock()
	defer w.mu.Unlock()

	events := Derive(w.previous, snapshots, w.now())

	next := make(map[string]printer.Snapshot, len(snapshots))
	for _, snapshot := range snapshots {
		next[snapshot.ID] = snapshot
	}

	w.previous = next
	w.ticks++

	for _, event := range events {
		w.counts[event.Kind]++
	}

	return events
}

// Counts is how many of each transition this process has derived since it started.
func (w *Watcher) Counts() map[string]int {
	w.mu.Lock()
	defer w.mu.Unlock()

	out := make(map[string]int, len(w.counts))
	for kind, count := range w.counts {
		out[string(kind)] = count
	}

	return out
}

// Ticks is how many comparisons have run since this process started.
func (w *Watcher) Ticks() int {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.ticks
}

// Hands is the fleet as the bot sees it: the readings this module holds, and the
// four host calls a card, a jobs screen and a command need.
//
// It is one type rather than four interfaces because every one of them is the same
// session to the same host, and a fake of it is a fake of one thing.
type Hands struct {
	feed  *printer.Feed
	fleet deviceapi.Fleet
}

// NewHands builds the fleet's hands over the readings and a fleet client.
func NewHands(feed *printer.Feed, client deviceapi.Fleet) *Hands {
	return &Hands{feed: feed, fleet: client}
}

// Snapshots is every printer with its reading and that reading's age.
func (h *Hands) Snapshots() []printer.Snapshot { return h.feed.Snapshots() }

// Record is one printer's live record.
func (h *Hands) Record(ctx context.Context, id string) (deviceapi.Device, error) {
	return h.fleet.Get(ctx, deviceapi.GetParams{ID: id})
}

// Jobs is the print on the bed and the one before it.
func (h *Hands) Jobs(ctx context.Context, id string) (deviceapi.Jobs, error) {
	return h.fleet.Jobs(ctx, deviceapi.JobsParams{ID: id})
}

// History is the prints that have ended, newest first, across every device this
// module may observe.
//
// One page and one call: /jobs draws ten lines, and a device-by-device read would
// be eight calls for a screen nobody asked twice about. The rows carry no device
// name — the platform's job row does not — so a line says which file and how it
// ended, and the notifications, which do name the printer, are where a person
// reads that.
func (h *Hands) History(ctx context.Context, limit int) ([]deviceapi.Job, error) {
	page, err := h.fleet.JobHistory(ctx, deviceapi.JobHistoryParams{Limit: limit})
	if err != nil {
		return nil, err
	}

	return page.Items, nil
}

// HistoryBetween is the prints that ended between two moments, for the one
// catch-up line a lost cursor earns.
func (h *Hands) HistoryBetween(ctx context.Context, from, to time.Time, limit int) ([]deviceapi.Job, error) {
	page, err := h.fleet.JobHistory(ctx, deviceapi.JobHistoryParams{From: from, To: to, Limit: limit})
	if err != nil {
		return nil, err
	}

	return page.Items, nil
}

// Command sends one capability verb to one printer.
func (h *Hands) Command(ctx context.Context, id, verb string) (deviceapi.Result, error) {
	return h.fleet.Command(ctx, deviceapi.CommandParams{ID: id, Verb: verb})
}

// CommandWith sends one capability verb with its arguments: a dialog action carries
// the button the machine offered and the dialog it belongs to, and nothing else in
// this build carries any.
func (h *Hands) CommandWith(ctx context.Context, id, verb string, args map[string]string) (deviceapi.Result, error) {
	return h.fleet.Command(ctx, deviceapi.CommandParams{ID: id, Verb: verb, Args: args})
}
