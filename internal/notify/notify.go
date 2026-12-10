// Package notify decides which durable events reach a chat, and what they say.
//
// # Notifications are separate messages, never edits
//
// The chat holds exactly one message that is a board: /fleet, a printer's card,
// its stop confirmation every one of them is an edit of that message, so the
// screen never accumulates. A notification is the opposite and deliberately so:
// it is sent, it stays, and it is what somebody scrolls back to on Saturday when
// they wonder why the dragon failed. An edit at 03:14 would overwrite whatever
// the operator was reading and leave no trace.
//
// # What is announced, and what is not
//
//   - a print starting, once, and a print ending — finished, failed or cancelled;
//   - a printer that needs a person: `awaiting_operator`, which means a dialog is
//     up and nothing happens until somebody answers it, with the machine's own
//     buttons on the message so it can be answered from the phone.
//
// Never progress: a farm of eight printers would send fifty messages a day and a
// person would stop reading all of them. Never a printer that merely went quiet
// or departed: a printer switched off overnight is not an alert, and `departed`
// is the issue reason that says exactly that.
//
// # An end with no outcome is not news at all
//
// The host records `unknown` for a row nobody said the end of, and on this farm
// that is usually not an end: it writes a fresh row every time the printer's job
// pointer flaps. Ten rows were observed for one printer in a day, six of them the
// same five-hour file alternating with an eight-minute one, every row idle with no
// start and no end time. Announced, that is a stream of "the print ended and the
// printer did not say how" lines naming whichever file the pointer happened to
// hold: alarming, contradictory, and about the host's bookkeeping rather than the
// print. So a settled frame that named no outcome announces nothing at all, with a
// dialog up or without one. The file and the moment are still kept per printer,
// because the start that follows an interruption of the same file within
// ResumeAfter reads as resumed — that is what happened: the print never stopped.
//
// # One start is one print
//
// A start is announced once, and the notifier keeps two things per printer in
// memory to know what "once" means: the file it is running, and when it last
// announced a start. A start naming the file already running is the same print
// still going. A start naming a different file moments after an announced start is
// the pointer flapping rather than two prints. A settle that really ended the print
// clears both, so the next start is announced however soon it comes, and a settle
// that named no outcome clears neither, because the print it names is still the one
// running. The memory dies with the process: a notifier that did not see the start
// says nothing about it.
//
// # Not a queue, and not a send
//
// A message this package hands over is written down first, in the module's own
// store, and that row is removed only when the send itself answered nil. A queue
// is memory: a restart, a kill or a crash takes whatever was waiting in it, and a
// notification cannot be recomputed from the next reading the way a board can. So
// a notification survives the process, and start-up replays the ones that are
// still news.
//
// # Volume is per chat, and so is a mute
//
// A chat chooses everything, errors only or nothing, and may mute one printer
// without going silent about the rest. Both live in the module's store, keyed by
// chat, because they change while the module runs and a settings save is a
// restart.
package notify

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/faults"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Volume words. They are the store's own spellings: the setting is written by a
// button press and read back here, and one closed set is better than two.
const (
	VolumeAll    = "all"
	VolumeErrors = "errors"
	VolumeOff    = "off"
)

// AttentionRepeat is how often one printer may repeat a "needs you" message.
// A dialog that stays up for an hour is one printer asking once every ten
// minutes, not sixty times.
const AttentionRepeat = 10 * time.Minute

// ResumeAfter is how long an interrupted print may take to come back and still
// read as the same print carrying on.
//
// The host closes the row and opens a new one in the same breath, so the start
// follows the settle by seconds. Fifteen minutes is a person answering the dialog,
// not a new print queued behind the old one: past it, a start of the same file is a
// start, and saying otherwise would dress a fresh print up as a resumption.
const ResumeAfter = 15 * time.Minute

// FlapWindow is how soon a start of a different file after an announced start is
// read as the printer's job pointer moving rather than as a second print.
//
// Prusa Connect writes a new job row every time the pointer a printer reports flips.
// Ten rows were observed for one printer in a day — the same five-hour file
// alternating with an eight-minute one — and every row idle, with no start and no
// end time. Two files trading places inside two minutes is that. A second print
// really beginning inside two minutes of the first is not a thing a person does by
// accident, and if they do it deliberately the start is announced once, two minutes
// later, when the pointer settles.
const FlapWindow = 2 * time.Minute

// Poster is where a notification goes. *telegram.Queue's send satisfies it
// through the adapter in main, so this package holds no queue.
//
// Send answers as soon as the message is accepted for sending — a queue's
// enqueue, not the network call — and receipt, when it is not nil, is called
// once with what the send itself answered. That split is the whole point: a
// poster that answered nil has promised nothing but a place in a queue, and the
// only thing that may say a message arrived is the receipt.
type Poster interface {
	Send(chatID int64, text string, markup *telegram.InlineKeyboardMarkup, receipt func(error)) error
}

// Outstanding is one notification written down and not yet delivered.
type Outstanding struct {
	// ID is the row's name in the outbox: a nonce, so the send that finishes
	// removes the row the send that started made.
	ID        string
	ChatID    int64
	Text      string
	Kind      string
	JobID     string
	CreatedAt time.Time
}

// Outbox is where a notification is kept between being written and being
// delivered, so a restart is not a silence.
//
// It is about delivery and never about dedupe: the announced ledger in the store
// stops an event being announced twice, and this only remembers a message that
// has not arrived anywhere yet.
type Outbox interface {
	// Keep writes one down and answers the id it was given.
	Keep(entry Outstanding) (string, error)
	// Done removes one, after its send returned nil.
	Done(id string) error
	// Waiting is every row, oldest first.
	Waiting() []Outstanding
}

// Options is how a notifier is built.
type Options struct {
	// FarmName is what the messages call this farm.
	FarmName string
	// Chats is every chat the bot speaks in, read at the moment of sending.
	Chats func() []int64
	// Volume is one chat's alert volume, in this package's words.
	Volume func(chatID int64) string
	// Muted reports whether a chat has muted one printer.
	Muted func(chatID int64, deviceID string) bool
	// Code is the short stable id a printer's buttons carry.
	Code func(deviceID string) string
	// DialogLabels is the machine's own button labels for a printer's dialog, in the
	// machine's order, read from the module's own reading of the printer's state
	// tree. Nil means none, and then a needs-you message falls back to the card and
	// the mute.
	//
	// It exists because the `issues.changed` frame often carries the dialog's code
	// and no button list at all: an MK4 raises an attention state with a code and
	// three buttons, and the frame the host publishes has only the code. The buttons
	// are in the state tree, which is where the press handler reads them from, and
	// this is the same reading the card draws.
	DialogLabels func(deviceID string) []string
	// Outbox is where a message is written down before it is queued, so one
	// Telegram has not taken survives the process. Nil is a module with no
	// store: it sends and forgets, which is all such an install can do.
	Outbox Outbox
	// Now is the clock. Nil takes time.Now.
	Now func() time.Time
	// Logf takes one line per message: queued, delivered, or neither.
	Logf func(format string, args ...any)
	// SpeaksIn reports whether this bot may still speak in a chat. A replay skips a
	// chat it may not: a row written before somebody was removed is not news for
	// them afterwards. Nil allows every chat, which is what a test wants.
	SpeaksIn func(chatID int64) bool
}

// Notifier turns events into messages, and decides which chats hear them.
type Notifier struct {
	options Options
	poster  Poster
	outbox  Outbox

	mu           sync.Mutex
	attention    map[string]time.Time
	interrupted  map[string]interruption
	running      map[string]string
	startedAt    map[string]time.Time
	sent         int
	skipped      int
	failed       int
	warnedNoChat bool
	warnedOutbox bool
}

// interruption is one print that ended with no outcome: the file it was printing,
// and when the frame arrived.
//
// It is memory and not a record. A restart loses it and the start that follows
// reads as a start, which is the honest answer for a process that did not see the
// interruption happen.
type interruption struct {
	file string
	at   time.Time
}

// New builds a notifier over a poster.
func New(options Options, poster Poster) *Notifier {
	if options.Now == nil {
		options.Now = time.Now
	}

	if options.Logf == nil {
		options.Logf = func(string, ...any) {}
	}

	if options.Chats == nil {
		options.Chats = func() []int64 { return nil }
	}

	if options.Volume == nil {
		options.Volume = func(int64) string { return VolumeAll }
	}

	if options.Muted == nil {
		options.Muted = func(int64, string) bool { return false }
	}

	if options.Code == nil {
		options.Code = func(string) string { return "" }
	}

	return &Notifier{
		options:     options,
		poster:      poster,
		outbox:      options.Outbox,
		attention:   map[string]time.Time{},
		interrupted: map[string]interruption{},
		running:     map[string]string{},
		startedAt:   map[string]time.Time{},
	}
}

// Announce hands one event to every chat that wants it.
//
// It is called on the goroutine reading the event stream, so it never waits: the
// poster's Send is the queue's non-blocking enqueue.
func (n *Notifier) Announce(held events.Event) {
	switch held.Kind {
	case events.JobStarted:
		line, quiet := n.begin(held)
		if quiet != "" {
			n.options.Logf("%s started %q; nothing is announced because %s",
				printer(held), held.File, quiet)

			return
		}

		n.each(held, VolumeAll, line, buttons(n.options.Code(held.DeviceID)))
	case events.JobSettled:
		// A print the host ended without saying how ended is never news. On this
		// farm it is usually not a print ending at all: the host writes a fresh row
		// for every flap of the printer's job pointer, all of them idle and without a
		// start or an end time, and announced they arrive as a stream of lines that
		// contradict each other about a print that is still running. The file and the
		// moment are kept, so the start that follows the same file can read as
		// resumed, and the running file is left alone: the print did not end.
		if held.Outcome == events.OutcomeUnknown || held.Outcome == "" {
			n.withhold(held)

			return
		}

		n.forget(held)

		volume := VolumeAll
		if errorsOnly(held) {
			volume = VolumeErrors
		}

		n.each(held, volume, settled(held), buttons(n.options.Code(held.DeviceID)))
	case events.IssuesChanged:
		if !held.NeedsPerson() || !n.first(held) {
			return
		}

		// The frame often carries the code and no buttons, so the labels come from the
		// machine's own reading when the frame has none. One decision, made once: the
		// sentence and the keys under it name the same buttons.
		labels := n.labels(held)

		n.each(held, VolumeErrors, needsPerson(held, labels),
			AttentionKeys(n.options.Code(held.DeviceID), labels))
	}
}

// CatchUp sends one line for everything that ended while this module was not
// listening. It is the only thing a lost cursor produces: not one message per
// print, which would be indistinguishable from news and would teach the operator
// to ignore the bot.
func (n *Notifier) CatchUp(from, to time.Time, jobs []deviceapi.Job) {
	if len(jobs) == 0 {
		return
	}

	text := catchUpText(from, to, jobs)

	for _, chat := range n.options.Chats() {
		if n.options.Volume(chat) == VolumeOff {
			continue
		}

		n.post(chat, text, nil, KindCatchUp, "")
	}
}

// each sends one message to every chat whose volume admits it and which has not
// muted this printer. markup is what the message carries under it, decided by the
// caller: the standard two keys, or the machine's own dialog buttons.
func (n *Notifier) each(held events.Event, least, text string, markup *telegram.InlineKeyboardMarkup) {
	if len(n.options.Chats()) == 0 {
		n.warnNoChat()

		return
	}

	for _, chat := range n.options.Chats() {
		if !admits(n.options.Volume(chat), least) {
			continue
		}

		if n.options.Muted(chat, held.DeviceID) {
			n.mu.Lock()
			n.skipped++
			n.mu.Unlock()

			continue
		}

		n.post(chat, text, markup, held.Kind, held.JobID)
	}
}

// warnNoChat says once that an announcement had nobody to go to.
//
// It is a log line and not a message because there is nowhere to send it. The
// state it describes is an install the bot has never been spoken to in, or one
// that reached a farmer before a private chat could be bound; saying it once per
// event would be noise on top of silence.
func (n *Notifier) warnNoChat() {
	n.mu.Lock()
	warned := n.warnedNoChat
	n.warnedNoChat = true
	n.mu.Unlock()

	if warned {
		return
	}

	n.options.Logf("nothing could be announced: no chat is registered as a place this bot speaks. Send /start in the chat that should be told")
}

// post writes one notification down and hands it over.
//
// The order is the point. The row is written before the message is offered to the
// queue, because a queue is memory: between the two there is a moment where the
// only copy of the message is in this process, and a kill in that moment loses it
// for ever. A store that cannot be written does not swallow the notification — an
// install with no data directory still has to work — so the failure is one line
// and the send goes ahead.
func (n *Notifier) post(chatID int64, text string, markup *telegram.InlineKeyboardMarkup, kind events.Kind, jobID string) {
	if n.poster == nil {
		return
	}

	id := ""

	if n.outbox != nil {
		kept, err := n.outbox.Keep(Outstanding{
			ChatID:    chatID,
			Text:      text,
			Kind:      string(kind),
			JobID:     jobID,
			CreatedAt: n.options.Now().UTC(),
		})
		if err != nil {
			n.warnOutbox(err)
		} else {
			id = kept
		}
	}

	n.hand(chatID, text, markup, id)
}

// hand offers one message to the poster, with the receipt that writes it off.
func (n *Notifier) hand(chatID int64, text string, markup *telegram.InlineKeyboardMarkup, id string) {
	err := n.poster.Send(chatID, text, markup, func(err error) { n.settled(id, chatID, text, err) })
	if err != nil {
		// The row stays: it is still undelivered, and the next start asks again.
		n.options.Logf("a notification to chat %d was not queued: %v", chatID, err)

		return
	}

	// Queued, and nothing more. A message that is in a queue is not in a chat, and
	// saying it had been sent is what hid a lost print for two hours on 2026-12-02.
	n.options.Logf("queued for chat %d: %s", chatID, clipText(text, 80))
}

// settled is the receipt: what the send itself answered, once it had been tried.
//
// It is called on the queue's goroutine, after the attempt, and it is the only
// place in this module that may say a message arrived.
func (n *Notifier) settled(id string, chatID int64, text string, err error) {
	if err != nil {
		n.mu.Lock()
		n.failed++
		n.mu.Unlock()

		// The row stays, which is the whole of the durability: a 429 for the next
		// three hours is a message that waits three hours or a restart, and it is
		// not a message that is gone.
		n.options.Logf("could not deliver to chat %d: %s (%v)", chatID, clipText(text, 80), err)

		return
	}

	if id != "" && n.outbox != nil {
		if err := n.outbox.Done(id); err != nil {
			n.options.Logf("chat %d has the message, but the record of it could not be cleared: %v", chatID, err)
		}
	}

	n.mu.Lock()
	n.sent++
	n.mu.Unlock()

	n.options.Logf("delivered to chat %d: %s", chatID, clipText(text, 80))
}

// warnOutbox says once that a notification could not be written down, and the
// message goes anyway. Once, because a broken directory fails every message and
// one line per print is a log nobody reads.
func (n *Notifier) warnOutbox(err error) {
	n.mu.Lock()
	warned := n.warnedOutbox
	n.warnedOutbox = true
	n.mu.Unlock()

	if warned {
		return
	}

	n.options.Logf("a notification could not be written down before it was sent, so a restart will lose it: %v", err)
}

// ResumeWindow is how old an undelivered notification may be and still be news.
//
// Six hours is longer than a rate limit (Telegram's longest measured here was
// three) and shorter than a night: a print that finished at 15:15 is worth saying
// at 21:00, and a print that finished at 15:15 is not worth saying at breakfast.
const ResumeWindow = 6 * time.Hour

// KindCatchUp is what the outbox records for the one line a lost cursor earns.
const KindCatchUp events.Kind = "catch_up"

// Resume enqueues every notification this module wrote down and never delivered,
// and answers how many went back in the queue and how many were too old.
//
// It runs once, at start-up, after the store is open and before anything else is
// announced. A replayed message carries no buttons: the message is the record,
// and a button is drawn against the screen and the print it was drawn against,
// which a restart cannot promise. The queue's own cooldown still holds — a bot
// Telegram asked to wait waits, and the replayed message waits with everything
// else.
//
// A kill in the instant between the send returning and the row being removed
// replays one message twice. That is the deliberate half of the trade: a
// duplicate is a message somebody reads twice, and a lost print is one they never
// read at all.
func (n *Notifier) Resume() (replayed, dropped int) {
	if n.outbox == nil || n.poster == nil {
		return 0, 0
	}

	now := n.options.Now()

	for _, held := range n.outbox.Waiting() {
		if n.options.SpeaksIn != nil && !n.options.SpeaksIn(held.ChatID) {
			dropped++

			if err := n.outbox.Done(held.ID); err != nil {
				n.options.Logf("a notification to a chat this bot no longer speaks in could not be dropped: %v", err)
			}

			continue
		}

		if now.Sub(held.CreatedAt) > ResumeWindow {
			dropped++

			if err := n.outbox.Done(held.ID); err != nil {
				n.options.Logf("an old notification to chat %d could not be dropped: %v", held.ChatID, err)
			}

			continue
		}

		n.hand(held.ChatID, held.Text, nil, held.ID)
		replayed++
	}

	if dropped > 0 {
		n.options.Logf("%d notification(s) were too old to be news and were dropped", dropped)
	}

	return replayed, dropped
}

// clipText shortens a message for a log line.
func clipText(text string, most int) string {
	runes := []rune(text)

	if len(runes) <= most {
		return text
	}

	return string(runes[:most]) + "…"
}

// first reports whether this printer has not asked for a person within the
// repeat window.
func (n *Notifier) first(held events.Event) bool {
	now := n.options.Now()

	n.mu.Lock()
	defer n.mu.Unlock()

	key := attentionKey(held)

	if last, asked := n.attention[key]; asked && now.Sub(last) < AttentionRepeat {
		return false
	}

	n.attention[key] = now

	return true
}

// attentionKey names one question rather than one printer.
//
// The window used to be keyed on the printer, and a farm that cleared a filament
// mismatch and then lost its steel sheet inside ten minutes was told about the first
// and not the second: two different faults, one message. A question the printer has
// just raised is news whatever it raised a moment ago, and the same question repeated
// inside the window is not.
func attentionKey(held events.Event) string {
	code := ""

	if held.Dialog != nil {
		code = strings.TrimSpace(held.Dialog.Code)
	}

	return held.DeviceID + "|" + code
}

// labels is the buttons to put under a needs-you message: the ones the frame
// carried, and the machine's own when it carried none.
//
// The order of preference is the order of trust. A frame that listed the buttons
// listed the buttons the machine had at the moment it published, so it wins. The
// state tree is the module's own reading of the same dialog and is what the press
// handler answers against, so it is the next best thing, and it is the only thing
// when the frame carries a code alone — which is what this farm's host does.
func (n *Notifier) labels(held events.Event) []string {
	if labels := dialogButtonLabels(held.Dialog); len(labels) > 0 {
		return labels
	}

	if n.options.DialogLabels == nil {
		return nil
	}

	return n.options.DialogLabels(held.DeviceID)
}

// withhold notes that a print ended with no outcome, so the start that follows can
// say what actually happened, and announces nothing.
//
// It keeps the file, the moment and the printer's running file: the print did not
// end, the host closed a row under it.
func (n *Notifier) withhold(held events.Event) {
	at := n.options.Now()

	n.mu.Lock()
	n.interrupted[held.DeviceID] = interruption{file: held.File, at: at}
	n.mu.Unlock()

	n.options.Logf("%s ended %q with no outcome; nothing is announced", printer(held), held.File)
}

// forgotRunning and forgotStart are the words a suppressed start is logged with: one
// line naming the printer and the file, and which of the two reasons silenced it.
const (
	forgotRunning = "the printer is already reported as running it"
	forgotStart   = "the previous start was moments ago"
)

// begin decides whether a print beginning is news, and answers the line it earns or
// the reason it earns none.
//
// Three questions, in this order, because each is coarser than the one before it:
//
//  1. Is this the print that was interrupted? A dialog went up, the host closed the
//     row, and the same file is running again. The print never stopped, so it reads
//     as resumed rather than as a second print.
//  2. Is this the file the printer is already reported as running? Then it is the
//     same print still going, and a second "started" for it contradicts the first.
//  3. Did this printer announce a start moments ago? Then a second file within two
//     minutes is the job pointer flapping, not a print anybody queued.
//
// A start that survives all three is announced, and becomes what the next start is
// measured against.
func (n *Notifier) begin(held events.Event) (line, quiet string) {
	now := n.options.Now()

	n.mu.Lock()
	defer n.mu.Unlock()

	if kept, known := n.interrupted[held.DeviceID]; known {
		// One start answers the note, whichever file it names: a print that did not
		// come back is not going to, and a note left behind would make every later
		// start of that printer look like a resumption.
		delete(n.interrupted, held.DeviceID)

		if now.Sub(kept.at) <= ResumeAfter && held.File != "" && held.File == kept.file {
			n.startedAt[held.DeviceID] = now

			return resumed(held), ""
		}
	}

	if running := n.running[held.DeviceID]; running != "" && running == held.File {
		return "", forgotRunning
	}

	if last, known := n.startedAt[held.DeviceID]; known && now.Sub(last) < FlapWindow {
		return "", forgotStart
	}

	n.running[held.DeviceID] = held.File
	n.startedAt[held.DeviceID] = now

	return started(held), ""
}

// forget clears what is known about a printer's print, once one has really ended.
//
// It is called for a finish, a failure and a cancellation, and never for a frame
// that named no outcome: that one is usually the host bookkeeping a flap, and the
// print it names is still the one running. Clearing the moment as well as the file
// is deliberate — a print that really ended frees the printer, so the next start is
// a new print however soon it comes, and a person restarting a print two minutes
// after it finished is not a flap.
func (n *Notifier) forget(held events.Event) {
	n.mu.Lock()
	delete(n.running, held.DeviceID)
	delete(n.startedAt, held.DeviceID)
	n.mu.Unlock()
}

// Counts is what the status route answers about this notifier.
//
// sent is what arrived: a message whose receipt said nil, which is the only event
// that counts. A message the queue took and Telegram refused is in failed, and it
// is still in the outbox waiting to be replayed.
func (n *Notifier) Counts() (sent, skipped int) {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.sent, n.skipped
}

// Failed is how many sends Telegram or the queue refused since this start. Each of
// them is still written down.
func (n *Notifier) Failed() int {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.failed
}

// admits reports whether a chat's volume hears one message.
//
// least is the quietest volume that still hears it: VolumeErrors for a failure or
// a printer that needs a person, VolumeAll for everything else. A chat on errors
// only therefore hears the first and not the second, and a chat on off hears
// neither.
func admits(volume, least string) bool {
	switch volume {
	case VolumeOff:
		return false
	case VolumeErrors:
		return least == VolumeErrors
	default:
		return true
	}
}

// errorsOnly reports whether a settled print is one an "errors only" chat wants: a
// failure. A finished print and one somebody cancelled are not errors, and a print
// that ended without an outcome is announced to nobody at all, so it is not asked
// about here.
func errorsOnly(held events.Event) bool {
	return held.Outcome == events.OutcomeFailed
}

// buttons is what a notification carries: a door back into the board, and a
// mute, so a printer that is noise in one chat is one tap away from silence.
//
// Both carry 10 bytes of callback data and neither carries a name: names are
// not bounded and callback_data is 64 bytes, so the button displays the printer
// and carries its short stable id.
func buttons(code string) *telegram.InlineKeyboardMarkup {
	if code == "" {
		return nil
	}

	return &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{{
		{Text: "Card", CallbackData: "c:" + code},
		{Text: "Mute this printer", CallbackData: "mt:" + code},
	}}}
}

// DialogPerRow is how many of the machine's buttons one row of a phone holds.
//
// A dialog offers two or three buttons and a machine may offer more. Telegram wraps
// a row that does not fit the screen, and a row of six is a row of unreadable
// slivers, so the keys are dealt out three at a time in the machine's own order.
const DialogPerRow = 3

// AttentionKeys is the machine's own buttons, in the machine's order, under the
// message that says the printer is asking.
//
// Nothing here is keyed by fault code. A dialog carries its buttons and they are
// read out of it: the sheet question offers Retry, Ignore and Abort and the filament
// question offers Change, Ok and Abort because the firmware says so, and a table in
// this package that named them would be a second source of truth that goes stale on
// the next firmware. What the code decides is the sentence in the message, and that
// is internal/faults.
//
// A dq payload names the printer by its short code and the button by its place in
// the list: the label is not bounded and callback_data is 64 bytes. The label is what
// a person reads and the index is what travels, so a long label costs the button
// nothing.
//
// The card and the mute stay underneath. A dialog gives a person a way to answer the
// machine; it does not take away the way back to the printer or the way to silence it.
func AttentionKeys(code string, labels []string) *telegram.InlineKeyboardMarkup {
	if code == "" || len(labels) == 0 {
		return buttons(code)
	}

	row := make([]telegram.InlineKeyboardButton, 0, DialogPerRow)
	rows := make([][]telegram.InlineKeyboardButton, 0, len(labels)/DialogPerRow+1)

	for index, label := range labels {
		label = strings.TrimSpace(label)
		if label == "" {
			// The place in the list is what a press carries, so an empty label is
			// skipped and the buttons after it keep their own index.
			continue
		}

		row = append(row, telegram.InlineKeyboardButton{
			Text:         clipText(label, maxButtonText),
			CallbackData: fmt.Sprintf("dq:%s:%d", code, index),
		})

		if len(row) == DialogPerRow {
			rows = append(rows, row)
			row = make([]telegram.InlineKeyboardButton, 0, DialogPerRow)
		}
	}

	if len(row) > 0 {
		rows = append(rows, row)
	}

	if len(rows) == 0 {
		return buttons(code)
	}

	return &telegram.InlineKeyboardMarkup{InlineKeyboard: append(rows, []telegram.InlineKeyboardButton{
		{Text: "Card", CallbackData: "c:" + code},
		{Text: "Mute this printer", CallbackData: "mt:" + code},
	})}
}

// maxButtonText is how many characters of a machine's label a key shows: Telegram
// refuses a longer one, and the ellipsis an elided label ends with is one of them.
const maxButtonText = 63

// started is the line a print beginning earns.
func started(held events.Event) string {
	line := "▶ " + printer(held) + " started"

	if held.File != "" {
		line += " · " + held.File
	}

	return line
}

// resumed is the line a print that carried on earns, and it is deliberately not
// "started": the print never stopped, the host closed one row and opened another
// while the printer asked something, and "started" three messages into an
// interruption is what made the operator ask whether the print had failed.
func resumed(held events.Event) string {
	line := "▲ " + printer(held) + " · resumed"

	if held.File != "" {
		line += " · " + held.File
	}

	return line
}

// settled is the line a print ending earns: one verb per outcome the platform
// reports.
//
// A frame that named no outcome never reaches here — Announce withholds it — and a
// word this build does not know is said as an end without being dressed up as a
// question mark or as a failure. Only one of these sentences is ever about a print
// ending, which is what makes the word wrong worth avoiding.
func settled(held events.Event) string {
	name := printer(held)
	file := held.File
	if file == "" {
		file = "its print"
	}

	switch held.Outcome {
	case events.OutcomeFinished:
		line := "✔ " + name + " finished · " + file
		if held.PrintingKnown {
			line += " · " + duration(held.Printing)
		}

		if held.FilamentKnown {
			line += " · " + grams(held.Filament)
		}

		return line
	case events.OutcomeFailed:
		return "✖ " + name + " · " + file + " · failed" + at(held) + machine(held)
	case events.OutcomeCancelled:
		return "✖ " + name + " · " + file + " · cancelled" + at(held)
	}

	return "• " + name + " · " + file + " · ended" + at(held)
}

// needsPerson is the line a printer that waits on a human earns.
//
// A dialog carries a code and often no words, so the sentence comes from the fault
// table: "needs you · the steel sheet isn't on the bed (13109) · Retry / Ignore /
// Abort". A code the table does not carry keeps the machine's words when there are
// any and gains Prusa's article for the number when there are not.
//
// labels is what the message will show as buttons, decided before this is called so
// the sentence and the keys cannot disagree.
func needsPerson(held events.Event, labels []string) string {
	if held.Dialog != nil {
		return AttentionText(printer(held), held.Dialog.Code, dialogWords(held.Dialog), labels)
	}

	line := "⚠ " + printer(held) + " needs you"

	issue, ok := held.Worst()
	if !ok {
		return line
	}

	detail := strings.TrimSpace(issue.Detail)
	if detail == "" {
		return line
	}

	return line + " · \"" + detail + "\""
}

// AttentionText is the line a printer that waits on a person earns, said from the
// parts a caller holds rather than from an event.
//
// It is here rather than in a caller because the notification and the message a Cancel
// puts back are the same sentence, and one of them must not drift from the other. The
// caller that has a printer.Snapshot hands in that reading's code, its own words and
// its buttons; the caller with the event hands in the same three.
func AttentionText(name, code, machine string, buttons []string) string {
	return "⚠ " + name + " needs you · " + faults.Sentence(code, machine, buttons)
}

// dialogWords is the machine's own heading or body, whichever it sent, folded onto one
// line: a dialog's body is several lines on a screen and a message in a chat has one.
func dialogWords(dialog *events.Dialog) string {
	if dialog == nil {
		return ""
	}

	if title := oneLine(dialog.Title); title != "" {
		return title
	}

	return oneLine(dialog.Text)
}

// dialogButtonLabels is the labels a dialog offers, and none for a printer that has
// no dialog up: an issues frame can carry the reason without the dialog when the host
// saw it in the issue list alone.
func dialogButtonLabels(dialog *events.Dialog) []string {
	if dialog == nil {
		return nil
	}

	return dialog.Buttons
}

// oneLine folds a machine's wording onto one line.
func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// at is how far the print had got when it ended, said only when the machine
// reported a progress.
func at(held events.Event) string {
	if !held.ProgressKnown {
		return ""
	}

	return fmt.Sprintf(" · %.0f%% done", clamp(held.Progress))
}

// machine is the machine's own last word, when it gave one. It is shown and
// never branched on: it is the firmware's vocabulary, not this module's.
func machine(held events.Event) string {
	if strings.TrimSpace(held.MachineState) == "" {
		return ""
	}

	return " (" + held.MachineState + ")"
}

// printer is what a message calls the printer, falling back to its id so a
// message about a printer this module has not named yet still says what it is
// about.
func printer(held events.Event) string {
	if name := strings.TrimSpace(held.Name); name != "" {
		return name
	}

	return held.DeviceID
}

// catchUpText is the one line a lost cursor earns.
func catchUpText(from, to time.Time, jobs []deviceapi.Job) string {
	counts := map[string]int{}
	failed := make([]string, 0, len(jobs))

	for _, job := range jobs {
		outcome := job.Outcome
		if outcome == "" {
			outcome = string(events.OutcomeUnknown)
		}

		counts[outcome]++

		if outcome == string(events.OutcomeFailed) {
			if name := jobName(job); name != "" {
				failed = append(failed, name)
			}
		}
	}

	order := []string{
		string(events.OutcomeFinished), string(events.OutcomeFailed),
		string(events.OutcomeCancelled), string(events.OutcomeUnknown),
	}

	words := make([]string, 0, len(order))

	for _, outcome := range order {
		if counts[outcome] > 0 {
			words = append(words, fmt.Sprintf("%d %s", counts[outcome], outcome))
		}
	}

	if len(words) == 0 {
		return ""
	}

	sort.Strings(failed)

	line := fmt.Sprintf("While I was offline (%s to %s): %s",
		from.UTC().Format("15:04"), to.UTC().Format("15:04"), strings.Join(words, ", "))

	if len(failed) > 0 {
		line += " (" + strings.Join(failed, ", ") + ")"
	}

	return line
}

// jobName is what a person calls one print's file.
func jobName(job deviceapi.Job) string {
	for _, held := range []string{job.DisplayName, job.Path} {
		if name := strings.TrimSpace(held); name != "" {
			if slash := strings.LastIndexAny(name, `/\`); slash >= 0 {
				name = name[slash+1:]
			}

			if name != "" {
				return name
			}
		}
	}

	return ""
}

// duration is a length of time as a chat reads it: 12m, 1h 12m.
func duration(d time.Duration) string {
	if d <= 0 {
		return "an instant"
	}

	minutes := int(d.Round(time.Minute) / time.Minute)
	if minutes < 1 {
		return "under a minute"
	}

	hours := minutes / 60
	minutes -= hours * 60

	if hours == 0 {
		return fmt.Sprintf("%dm", minutes)
	}

	if minutes == 0 {
		return fmt.Sprintf("%dh", hours)
	}

	return fmt.Sprintf("%dh %dm", hours, minutes)
}

// grams is a filament reading in the unit a person uses. The machine reports
// millimetres, and 1.75 mm filament is 2.405 mm² of a round: 1 mm is 0.002405
// cm³, and PLA is about 1.24 g/cm³. The figure is an estimate and the message
// says so by rounding it to whole grams.
func grams(millimetres float64) string {
	const gramsPerMillimetre = 2.405e-3 * 1.24

	return fmt.Sprintf("about %.0f g", millimetres*gramsPerMillimetre)
}

// clamp holds a progress to the range a progress can have.
func clamp(value float64) float64 {
	switch {
	case value < 0:
		return 0
	case value > 100:
		return 100
	}

	return value
}
