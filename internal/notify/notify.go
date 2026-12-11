// Package notify decides which durable events are news, and what they say.
//
// # Where the news lands depends on the chat
//
// A one-to-one chat is a conversation: the news is a message of its own, so the phone
// announces it and the chat keeps a record. A group is a board: the news is a line held
// above that printer's card for a few minutes and then dropped, because a message per
// printer per event would bury the conversation the group exists for.
//
// Telegram's rule decides the split — it buzzes for a message and says nothing when a
// message is edited, so an edit answers only somebody who happens to be looking at that
// message. `docs/messages.md` is the model; this package applies it.
//
// Either way the news is written down in the module's own store before anything is sent,
// and the row goes when the far end accepted it: a message when Telegram took it, a line
// when the edit that carried it returned.
//
// # What is announced, and what is not
//
//   - a print starting, once, and a print ending — finished, failed or cancelled;
//   - a printer that needs a person: `awaiting_operator`, which means a dialog is
//     up and nothing happens until somebody answers it. The line says what the
//     machine is asking, and the machine's own buttons are drawn on the card under
//     it, so it can be answered from the phone;
//   - a printer nobody can hear from any more, once, because a machine that has
//     stopped reporting is the other half of "is anything wrong".
//
// Never progress: a farm of eight printers would write fifty lines a day and a person
// would stop reading all of them. Never `departed` on its own: a printer switched off
// overnight is not an alert and `departed` is the issue reason that says exactly that.
//
// # An end with no outcome is not news at all
//
// The host records `unknown` for a row nobody said the end of, and on this farm that
// is usually not an end: it writes a fresh row every time the printer's job pointer
// flaps. Ten rows were observed for one printer in a day, six of them the same
// five-hour file alternating with an eight-minute one, every row idle with no start
// and no end time. Announced, that is a stream of "the print ended and the printer did
// not say how" lines naming whichever file the pointer happened to hold: alarming,
// contradictory, and about the host's bookkeeping rather than the print. So a settled
// frame that named no outcome writes nothing at all, with a dialog up or without one.
// The file and the moment are still kept per printer, because the start that follows
// an interruption of the same file within ResumeAfter reads as resumed — that is what
// happened: the print never stopped.
//
// # One start is one print
//
// A start is announced once, and the notifier keeps two things per printer in memory
// to know what "once" means: the file it is running, and when it last announced a
// start. A start naming the file already running is the same print still going. A
// start naming a different file moments after an announced start is the pointer
// flapping rather than two prints. A settle that really ended the print clears both,
// so the next start is announced however soon it comes, and a settle that named no
// outcome clears neither, because the print it names is still the one running. The
// memory dies with the process: a notifier that did not see the start says nothing
// about it.
//
// # Volume is per chat, and so is a mute
//
// A chat chooses everything, errors only or nothing, and may mute one printer without
// going silent about the rest. Both live in the module's store, keyed by chat, because
// they change while the module runs and a settings save is a restart.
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

// How often one printer may repeat a "needs you" line.
//
// The operator set these on 2026-12-11: a dialog that stays up is worth a reminder every half
// hour while it is fresh, and once an hour after that. The first two hours are when somebody is
// probably still in the room and the machine is holding a print; after that it is a machine
// somebody has decided to leave, and an alarm clock that keeps ringing is one they turn off.
const (
	AttentionRepeat    = 30 * time.Minute
	AttentionSettlesAt = 2 * time.Hour
	AttentionLater     = time.Hour
)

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

// Line is what a notification has become: an ask that one printer's message be
// redrawn, because a line has just been written down for it.
//
// It is one call and it returns at once — the paint is the queue's job, not this
// goroutine's — and it promises nothing about whether the edit landed. The row in the
// outbox is what says that: it goes when the message carrying it returned nil, and it
// is still there when nothing did.
type Line interface {
	Notice(chatID int64, deviceID string)
}

// LineFor is how long one line is held above a card.
//
// A print that started is worth knowing about while somebody is looking at the card,
// and it is clutter in a message read an hour later. Five minutes is longer than a
// person takes to glance at a phone and shorter than an evening, and the row carries
// its own expiry so that a restart cannot lengthen it.
const LineFor = 5 * time.Minute

// Outstanding is one line written down and not yet shown in the message it belongs to.
type Outstanding struct {
	// ID is the row's name in the outbox: a nonce, so the paint that finishes removes
	// the row the write that started made.
	ID string
	// ChatID is the chat whose printer message carries it.
	ChatID int64
	// DeviceID is the printer whose message it belongs in. It is what makes a row
	// deliverable now that a notification is an edit: without it there is no message
	// to put the line in.
	DeviceID string
	Text     string
	Kind     string
	JobID    string
	// CreatedAt is when the line was written down, and Until is when it stops being
	// news.
	CreatedAt time.Time
	Until     time.Time
}

// Outbox is where a line is kept between being written and being shown, so a restart
// is not a silence.
//
// It is about delivery and never about dedupe: the announced ledger in the store
// stops an event being announced twice, and this only remembers a line that has not
// reached a message yet.
type Outbox interface {
	// Keep writes one down and answers the id it was given.
	Keep(entry Outstanding) (string, error)
	// Done removes one, after the edit that carried it returned nil.
	Done(id string) error
	// Waiting is every row, oldest first.
	Waiting() []Outstanding
}

// Options is how a notifier is built.
type Options struct {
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

	// Private reports whether a chat is one person talking to this bot rather than a
	// group reading a board. News about a printer losing contact is posted there as a
	// message of its own, because a message is the only thing Telegram announces; in a
	// group the same news stays a line inside the message that shows the printer. Nil
	// keeps every chat on the line, which is what this did before.
	Private func(chatID int64) bool

	// Say posts one message into a chat and calls receipt with what the send itself answered,
	// after the attempt: nil for a message Telegram took, and the error for one it did not.
	//
	// receipt is where the outbox row is dropped on success and where a failure is counted, and
	// it is the same bargain a line makes: the row goes when the far end accepted the message,
	// not when this process handed it to the queue. A send the queue has to keep for later leaves
	// the row where it is, and the next start replays it. Nil leaves every chat on the line, which
	// is what a test that never sets it expects.
	Say func(chatID int64, text string, receipt func(error)) error
}

// Notifier turns events into lines, and decides which chats and printers get them.
type Notifier struct {
	options Options
	line    Line
	outbox  Outbox

	mu           sync.Mutex
	attention    map[string]time.Time
	opened       map[string]time.Time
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

// New builds a notifier. line may be nil, and then a line is written down and nothing
// is asked to redraw — which is the honest shape of a module with no message to put it
// in rather than a notifier that pretends to have said something.
func New(options Options, line Line) *Notifier {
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
		line:        line,
		outbox:      options.Outbox,
		attention:   map[string]time.Time{},
		opened:      map[string]time.Time{},
		interrupted: map[string]interruption{},
		running:     map[string]string{},
		startedAt:   map[string]time.Time{},
	}
}

// Announce turns one event into a line for every chat that wants it.
//
// It is called on the goroutine reading the event stream, so it never waits: writing
// the row is one store write under the store's own lock and the notice is a counter
// and a wake.
func (n *Notifier) Announce(held events.Event) {
	switch held.Kind {
	case events.JobStarted:
		line, quiet := n.begin(held)
		if quiet != "" {
			n.options.Logf("%s started %q; nothing is said because %s",
				printer(held), held.File, quiet)

			return
		}

		n.each(held, VolumeAll, line)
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

		n.each(held, volume, settled(held))
	case events.IssuesChanged:
		if !held.NeedsPerson() || !n.first(held) {
			return
		}

		// The frame often carries the code and no buttons, so the labels come from the
		// machine's own reading when the frame has none. One decision, made once: the
		// sentence names the buttons the card will show under it.
		n.each(held, VolumeErrors, needsPerson(held, n.labels(held)))
	}
}

// WentQuiet writes one line for a printer nobody can hear from any more.
//
// It is the other half of "is anything wrong": a machine that stopped reporting is not
// an alert — it is off, or unplugged, or its network went — but a person looking at a
// chat wants to know why a card has stopped moving. So it is a line and not an alert,
// it is said once per transition (the caller watches the transitions), and it is
// gated on `everything`, because a chat that asked for errors only did not ask for a
// printer being off overnight.
func (n *Notifier) WentQuiet(deviceID, name string, silent time.Duration) {
	if strings.TrimSpace(deviceID) == "" {
		return
	}

	text := "… " + name + " is not reporting"

	if silent > 0 {
		text += " · last heard " + duration(silent)
	}

	for _, chat := range n.options.Chats() {
		if !admits(n.options.Volume(chat), VolumeAll) {
			continue
		}

		if n.options.Muted(chat, deviceID) {
			n.mu.Lock()
			n.skipped++
			n.mu.Unlock()

			continue
		}

		n.post(chat, deviceID, text, string(events.IssuesChanged), "")
	}
}

// ReportingAgain is what a printer answering again earns. It is said whether or not the
// departure was: a machine already away when the module started has no departure line to
// close, and the person who power-cycled it still wants to be told it came back.
func (n *Notifier) ReportingAgain(deviceID, name string) {
	if strings.TrimSpace(deviceID) == "" {
		return
	}

	text := "… " + name + " is reporting again"

	for _, chat := range n.options.Chats() {
		if !admits(n.options.Volume(chat), VolumeAll) {
			continue
		}

		if n.options.Muted(chat, deviceID) {
			n.mu.Lock()
			n.skipped++
			n.mu.Unlock()

			continue
		}

		n.post(chat, deviceID, text, string(events.IssuesChanged), "")
	}
}

// CatchUp writes one line for everything that ended while this module was not
// listening. It is the only thing a lost cursor produces: not one message per print,
// which would be indistinguishable from news and would teach the operator to ignore
// the bot.
//
// The line is about the farm rather than about one machine, so it goes in the console:
// it is the one message every chat holds, and a printer whose card happens to be the
// one somebody is reading is not the right place for "three prints ended while I was
// offline".
func (n *Notifier) CatchUp(from, to time.Time, jobs []deviceapi.Job) {
	if len(jobs) == 0 {
		return
	}

	text := catchUpText(from, to, jobs)

	for _, chat := range n.options.Chats() {
		if n.options.Volume(chat) == VolumeOff {
			continue
		}

		n.notice(chat, text, string(KindCatchUp))
	}
}

// each writes one line for every chat whose volume admits it and which has not muted
// this printer.
func (n *Notifier) each(held events.Event, least, text string) {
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

		n.post(chat, held.DeviceID, text, string(held.Kind), held.JobID)
	}
}

// warnNoChat says once that a line had nobody to go to.
//
// It is a log line and not a message because there is nowhere to send it. The state it
// describes is an install the bot has never been spoken to in, or one that reached a
// farmer before a chat could be bound; saying it once per event would be noise on top
// of silence.
func (n *Notifier) warnNoChat() {
	n.mu.Lock()
	warned := n.warnedNoChat
	n.warnedNoChat = true
	n.mu.Unlock()

	if warned {
		return
	}

	n.options.Logf("nothing could be written down: no chat is registered as a place this bot speaks. Send /start in the chat that should be told")
}

// post writes one line down and asks for the message that will carry it.
//
// The order is the point. The row is written before anything is asked to redraw,
// because a paint is memory: between the two there is a moment where the only copy of
// the line is in this process's hand, and a kill in that moment loses it for ever. A
// store that cannot be written does not swallow the line — an install with no data
// directory still has to work — so the failure is one line in the log and the notice
// goes ahead, which draws the card without the news.
func (n *Notifier) post(chatID int64, deviceID, text, kind, jobID string) {
	n.deliver(chatID, deviceID, text, kind, jobID, n.speaksPrivately(chatID))
}

// notice says one thing about the farm rather than about a printer, and always as a message.
//
// There is no card to draw it above: the catch-up line names no printer, so a row keyed to no
// printer is drawn by nothing, and asking for a repaint of it was asking a message that does not
// show that printer to carry a line about no printer at all. It is a message in every chat, and
// it is rare by construction — one per resynchronisation.
func (n *Notifier) notice(chatID int64, text, kind string) {
	n.deliver(chatID, "", text, kind, "", true)
}

// speaksPrivately reports whether this chat is one person talking to the bot, which is the chat
// that gets news as a message.
func (n *Notifier) speaksPrivately(chatID int64) bool {
	return n.options.Say != nil && n.options.Private != nil && n.options.Private(chatID)
}

// deliver writes one piece of news down and then either sends it as a message or asks for the
// message that will carry it as a line.
//
// A row for a line expires in five minutes, because a line drawn after that is news about a
// moment that has passed. A row for a message does not expire on that clock: nothing draws it, so
// it waits out the replay window and is re-sent at the next start if the send never landed.
func (n *Notifier) deliver(chatID int64, deviceID, text, kind, jobID string, asMessage bool) {
	now := n.options.Now().UTC()

	until := now.Add(LineFor)
	if asMessage {
		until = time.Time{}
	}

	id := ""

	if n.outbox != nil {
		kept, err := n.outbox.Keep(Outstanding{
			ChatID:    chatID,
			DeviceID:  deviceID,
			Text:      text,
			Kind:      kind,
			JobID:     jobID,
			CreatedAt: now,
			Until:     until,
		})
		if err != nil {
			n.warnOutbox(err)
		} else {
			id = kept
		}
	}

	// A one-to-one chat is a conversation, so the news is a message: the phone announces it and
	// the person can scroll back to it on Saturday. A group is a board read in place, so the news
	// is a line inside the message that shows the printer — a message per printer per event would
	// bury the conversation the group exists for.
	if asMessage && n.options.Say != nil {
		n.tell(chatID, deviceID, text, id, kind)

		return
	}

	if n.line != nil {
		n.line.Notice(chatID, deviceID)
	}

	n.mu.Lock()
	n.sent++
	n.mu.Unlock()

	if id == "" {
		n.options.Logf("written for chat %d and printer %q, with nowhere durable to keep it: %s",
			chatID, deviceID, clipText(text, 80))

		return
	}

	n.options.Logf("written for chat %d and printer %q: %s", chatID, deviceID, clipText(text, 80))
}

// tell sends one piece of news as a message of its own, and drops its row once Telegram has
// taken it.
//
// The row is written before the send and removed after it returns, which is the same durability
// a line has: a process killed between the two replays the message at the next start rather than
// losing it. A 429 or a timeout leaves the row where it is, and the replay sends it — one message,
// late, which is the cheaper failure than one message that never arrived.
func (n *Notifier) tell(chatID int64, deviceID, text, id, kind string) {
	// A message carries no keys, so a sentence that names the machine's buttons must say where
	// they are. The card is a message of its own and it is pinned, which is where a person answers.
	if kind == string(events.IssuesChanged) {
		text += "\n\nThe card for this printer has the buttons."
	}

	if err := n.options.Say(chatID, text, n.receipt(id, chatID, deviceID, text)); err != nil {
		n.mu.Lock()
		n.failed++
		n.mu.Unlock()

		n.options.Logf("the message to chat %d about printer %q was not queued: %v", chatID, deviceID, err)

		return
	}

	n.mu.Lock()
	n.sent++
	n.mu.Unlock()

	n.options.Logf("queued for chat %d: %s", chatID, clipText(text, 80))
}

// receipt is what the sender reports back once the attempt has been made: the row that promised the
// message goes on success, and a failure is counted and left for the next start to replay.
func (n *Notifier) receipt(id string, chatID int64, deviceID, text string) func(error) {
	return func(err error) {
		if err != nil {
			n.mu.Lock()
			n.failed++
			n.mu.Unlock()

			n.options.Logf("could not deliver to chat %d the news about printer %q: %v", chatID, deviceID, err)

			return
		}

		if id != "" && n.outbox != nil {
			if err := n.outbox.Done(id); err != nil {
				n.options.Logf("the message to chat %d was delivered and its row could not be removed: %v", chatID, err)
			}
		}

		n.options.Logf("delivered to chat %d: %s", chatID, clipText(text, 80))
	}
}

// warnOutbox says once that a line could not be written down, and the notice goes
// anyway. Once, because a broken directory fails every line and one log line per print
// is a log nobody reads.
func (n *Notifier) warnOutbox(err error) {
	n.mu.Lock()
	warned := n.warnedOutbox
	n.warnedOutbox = true
	n.mu.Unlock()

	if warned {
		return
	}

	n.options.Logf("a line could not be written down before it was drawn, so a restart will lose it: %v", err)
}

// ResumeWindow is how old a line may be and still be news.
//
// Six hours is longer than a rate limit (Telegram's longest measured here was three)
// and shorter than a night: a print that finished at 15:15 is worth saying at 21:00,
// and a print that finished at 15:15 is not worth saying at breakfast. It is longer
// than LineFor on purpose: this is the row a process died holding, which was news when
// it was written, and the paint that finally carries it is the one that decides
// whether the line it draws is still inside its own window.
const ResumeWindow = 6 * time.Hour

// KindCatchUp is what the outbox records for the one line a lost cursor earns.
const KindCatchUp events.Kind = "catch_up"

// Resume asks for every line this module wrote down and never showed, and answers how
// many were asked for and how many were too old to be news at all.
//
// It runs once, at start-up, after the store is open and before anything else is
// announced. A replayed line is not drawn here: the notice asks the painter, the
// painter composes the line above the card from the row, and the row goes when that
// edit returned nil. A row whose own window has passed is dropped instead of drawn,
// because a line is held for a few minutes and a restart in the middle of the night
// must not put last night's print above this morning's card.
//
// A kill in the instant between the edit returning and the row being removed draws one
// line twice. That is the deliberate half of the trade: a duplicate is a line somebody
// reads twice, and a lost print is one they never read at all.
func (n *Notifier) Resume() (replayed, dropped int) {
	if n.outbox == nil {
		return 0, 0
	}

	now := n.options.Now()

	for _, held := range n.outbox.Waiting() {
		if n.options.SpeaksIn != nil && !n.options.SpeaksIn(held.ChatID) {
			dropped++

			if err := n.outbox.Done(held.ID); err != nil {
				n.options.Logf("a line for a chat this bot no longer speaks in could not be dropped: %v", err)
			}

			continue
		}

		if now.Sub(held.CreatedAt) > ResumeWindow || (!held.Until.IsZero() && !now.Before(held.Until)) {
			dropped++

			if err := n.outbox.Done(held.ID); err != nil {
				n.options.Logf("an old line for chat %d could not be dropped: %v", held.ChatID, err)
			}

			continue
		}

		// A row is replayed as whatever it was: a message in a one-to-one chat, a notice about the
		// farm in any chat, a line in a group. Sending the message here and dropping its row on
		// success is the same bargain the first attempt made, one process later.
		if held.DeviceID == "" || n.speaksPrivately(held.ChatID) {
			if n.options.Say == nil {
				continue
			}

			if err := n.options.Say(held.ChatID, held.Text, n.receipt(held.ID, held.ChatID, held.DeviceID, held.Text)); err != nil {
				n.options.Logf("a message for chat %d could not be sent again: %v", held.ChatID, err)

				continue
			}

			replayed++

			continue
		}

		if n.line != nil {
			n.line.Notice(held.ChatID, held.DeviceID)
		}

		replayed++
	}

	if dropped > 0 {
		n.options.Logf("%d line(s) were too old to be news and were dropped", dropped)
	}

	return replayed, dropped
}

// clipText shortens a message for a log line, counting the ellipsis inside `most`: the
// limit is what a person reads, not what is kept. It is the same rule
// internal/printer cuts a dialog to, so a ceiling means one thing in both places.
func clipText(text string, most int) string {
	runes := []rune(text)

	if len(runes) <= most {
		return text
	}

	if most < 1 {
		return ""
	}

	return strings.TrimRight(string(runes[:most-1]), " ") + "…"
}

// first reports whether this printer has not asked for a person within the
// repeat window.
func (n *Notifier) first(held events.Event) bool {
	now := n.options.Now()

	n.mu.Lock()
	defer n.mu.Unlock()

	key := attentionKey(held)

	window := AttentionRepeat

	if opened, asked := n.opened[key]; asked && now.Sub(opened) >= AttentionSettlesAt {
		window = AttentionLater
	}

	if last, asked := n.attention[key]; asked && now.Sub(last) < window {
		return false
	}

	if _, asked := n.opened[key]; !asked {
		n.opened[key] = now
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

// DialogKeys is the machine's own buttons as rows of a message's keyboard, in the
// machine's order, three to a row.
//
// Nothing here is keyed by fault code. A dialog carries its buttons and they are read
// out of it: the sheet question offers Retry, Ignore and Abort and the filament
// question offers Change, Ok and Abort because the firmware says so, and a table in
// this package that named them would be a second source of truth that goes stale on
// the next firmware. What the code decides is the sentence above them, and that is
// internal/faults.
//
// A dq payload names the printer by its short code and the button by its place in the
// list: the label is not bounded and callback_data is 64 bytes. The label is what a
// person reads and the index is what travels, so a long label costs the button
// nothing.
//
// It is exported because the printer's own message draws them now: a card that shows a
// machine asking something carries the keys that answer it, and the card's own keys
// stay underneath.
func DialogKeys(code string, labels []string) [][]telegram.InlineKeyboardButton {
	if code == "" || len(labels) == 0 {
		return nil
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

	return rows
}

// AttentionKeys is the machine's own buttons with the card and the mute underneath,
// for the two screens that still draw a question of their own: the confirmation that
// says the question changed, and the Cancel that puts it back.
//
// The card and the mute stay because a dialog gives a person a way to answer the
// machine; it does not take away the way back to the printer or the way to silence it.
func AttentionKeys(code string, labels []string) *telegram.InlineKeyboardMarkup {
	rows := DialogKeys(code, labels)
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

// maxDialogWords is the most of a machine's own wording one line carries. A dialog's
// fields are the device's own strings with nothing bounding them, so the reading this
// package is handed is cut at the ceiling the printer's record is read at
// (internal/printer states the same 200 for a body and 100 for a heading), and one
// long sentence on the frame cannot make a line longer than one long sentence on the
// record.
const maxDialogWords = 200

// dialogWords is the machine's own heading or body, whichever it sent, folded onto one
// line and cut to what a line in a chat holds: a dialog's body is several lines on a
// screen and a message in a chat has one.
func dialogWords(dialog *events.Dialog) string {
	if dialog == nil {
		return ""
	}

	words := oneLine(dialog.Text)
	if title := oneLine(dialog.Title); title != "" {
		words = title
	}

	return clipText(words, maxDialogWords)
}

// dialogButtonLabels is the labels a dialog offers, and none for a printer that has
// no dialog up: an issues frame can carry the reason without the dialog when the host
// saw it in the issue list alone.
//
// Every label keeps its place in the list, because the place is what a press carries:
// an empty label is left as an empty entry for the key builder to skip rather than
// dropped here, which would make every button after it answer for its neighbour.
func dialogButtonLabels(dialog *events.Dialog) []string {
	if dialog == nil {
		return nil
	}

	labels := make([]string, 0, len(dialog.Buttons))
	for _, label := range dialog.Buttons {
		labels = append(labels, clipText(oneLine(label), maxButtonText))
	}

	return labels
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
