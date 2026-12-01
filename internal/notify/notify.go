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
//   - a print starting, and a print ending — finished, failed, cancelled, or
//     unknown, which is "I don't know how it ended" and never "failed";
//   - a printer that needs a person: `awaiting_operator`, which means a dialog is
//     up and nothing happens until somebody answers it.
//
// Never progress: a farm of eight printers would send fifty messages a day and a
// person would stop reading all of them. Never a printer that merely went quiet
// or departed: a printer switched off overnight is not an alert, and `departed`
// is the issue reason that says exactly that.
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

// Poster is where a notification goes. *telegram.Queue's Send satisfies it
// through the adapter in main, so this package holds no queue.
type Poster interface {
	Send(chatID int64, text string, markup *telegram.InlineKeyboardMarkup) error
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
	// Now is the clock. Nil takes time.Now.
	Now func() time.Time
	// Logf takes one line per message that could not be queued.
	Logf func(format string, args ...any)
}

// Notifier turns events into messages, and decides which chats hear them.
type Notifier struct {
	options Options
	poster  Poster

	mu           sync.Mutex
	attention    map[string]time.Time
	sent         int
	skipped      int
	warnedNoChat bool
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

	return &Notifier{options: options, poster: poster, attention: map[string]time.Time{}}
}

// Announce hands one event to every chat that wants it.
//
// It is called on the goroutine reading the event stream, so it never waits: the
// poster's Send is the queue's non-blocking enqueue.
func (n *Notifier) Announce(held events.Event) {
	switch held.Kind {
	case events.JobStarted:
		n.each(held, VolumeAll, started(held))
	case events.JobSettled:
		volume := VolumeAll
		if errorsOnly(held) {
			volume = VolumeErrors
		}

		n.each(held, volume, settled(held))
	case events.IssuesChanged:
		if !held.NeedsPerson() || !n.first(held) {
			return
		}

		n.each(held, VolumeErrors, needsPerson(held))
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

		n.post(chat, text, nil)
	}
}

// each sends one message to every chat whose volume admits it and which has not
// muted this printer.
func (n *Notifier) each(held events.Event, least string, text string) {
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

		n.post(chat, text, buttons(n.options.Code(held.DeviceID)))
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

// post queues one message.
func (n *Notifier) post(chatID int64, text string, markup *telegram.InlineKeyboardMarkup) {
	if n.poster == nil {
		return
	}

	if err := n.poster.Send(chatID, text, markup); err != nil {
		n.options.Logf("a notification to chat %d was not queued: %v", chatID, err)

		return
	}

	n.mu.Lock()
	n.sent++
	n.mu.Unlock()

	// One line per message, because a counter cannot answer the question an operator
	// actually asks: which of these did I get? A notification is a transition and not
	// a tick, so one line is the same rule the rest of this module logs by.
	n.options.Logf("sent to chat %d: %s", chatID, clipText(text, 80))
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

	if last, asked := n.attention[held.DeviceID]; asked && now.Sub(last) < AttentionRepeat {
		return false
	}

	n.attention[held.DeviceID] = now

	return true
}

// Counts is what the status route answers about this notifier.
func (n *Notifier) Counts() (sent, skipped int) {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.sent, n.skipped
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

// errorsOnly reports whether a settled print is one an "errors only" chat wants:
// a failure or a print nobody can say the end of. A finished print and one
// somebody cancelled are not errors.
func errorsOnly(held events.Event) bool {
	return held.Outcome == events.OutcomeFailed || held.Outcome == events.OutcomeUnknown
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

// started is the line a print beginning earns.
func started(held events.Event) string {
	line := "▶ " + printer(held) + " started"

	if held.File != "" {
		line += " · " + held.File
	}

	return line
}

// settled is the line a print ending earns. The outcome decides the verb, and
// `unknown` gets its own sentence rather than the nearest of the other three.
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
	case events.OutcomeUnknown:
		return "? " + name + " · " + file + " · I don't know how it ended — the printer said nothing" + at(held)
	}

	return "? " + name + " · " + file + " · ended" + at(held)
}

// needsPerson is the line a printer that waits on a human earns.
func needsPerson(held events.Event) string {
	line := "⚠ " + printer(held) + " needs you"

	if held.Dialog != nil {
		title := strings.TrimSpace(held.Dialog.Title)
		if title == "" {
			title = strings.TrimSpace(held.Dialog.Text)
		}

		if title != "" {
			line += " · \"" + title + "\""
		}

		return line
	}

	if issue, ok := held.Worst(); ok && strings.TrimSpace(issue.Detail) != "" {
		line += " · \"" + strings.TrimSpace(issue.Detail) + "\""
	}

	return line
}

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
