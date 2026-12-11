package notify_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
)

// message is one line a notifier wrote down for one printer's message.
type message struct {
	chat   int64
	device string
	text   string
}

// notice is one ask for a message to be redrawn.
type notice struct {
	chat   int64
	device string
}

// poster is where a notifier's lines land in a test: the outbox it writes rows to, and
// the notices it asks for.
//
// There is no send here at all, which is the point of this release. A notification is
// a line held above a printer's card; the only thing that puts it there is the paint
// the notice asks for, and that paint is internal/bot's job and its own tests'.
type poster struct {
	mu      sync.Mutex
	box     *outbox
	notices []notice
}

// rows is this recorder's outbox, made on first use so a test that never asks for one
// still has somewhere for the rows to go.
func (p *poster) rows() *outbox {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.box == nil {
		p.box = &outbox{}
	}

	return p.box
}

// Notice records that one message was asked to redraw.
func (p *poster) Notice(chatID int64, deviceID string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.notices = append(p.notices, notice{chat: chatID, device: deviceID})
}

// messages is every line the notifier wrote down, in the order it wrote them.
func (p *poster) messages() []message {
	rows := p.rows().Waiting()

	out := make([]message, 0, len(rows))

	for _, row := range rows {
		out = append(out, message{chat: row.ChatID, device: row.DeviceID, text: row.Text})
	}

	return out
}

// noticed is every message the notifier asked to redraw.
func (p *poster) noticed() []notice {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]notice(nil), p.notices...)
}

// delivered is what a paint earns: the rows it carried are taken away, and the message
// is the thing that showed them.
func (p *poster) delivered() {
	p.rows().empty()
}

// notifier builds one over a single chat with the default volume.
func notifier(p *poster, options notify.Options) *notify.Notifier {
	if options.FarmName == "" {
		options.FarmName = "Garage farm"
	}

	if options.Chats == nil {
		options.Chats = func() []int64 { return []int64{-100} }
	}

	if options.Code == nil {
		options.Code = func(string) string { return "ab12cd34" }
	}

	if options.Outbox == nil {
		options.Outbox = p.rows()
	}

	return notify.New(options, p)
}

// TestAStartedPrintIsOneLineForThatPrinter is the shape this release gives a
// notification: a line, written down against the printer's own message, and no keys of
// its own. The buttons a person presses are the card's, drawn under the line by the
// message itself.
func TestAStartedPrintIsOneLineForThatPrinter(t *testing.T) {
	held := &poster{}
	notified := notifier(held, notify.Options{})

	notified.Announce(events.Event{
		Kind:     events.JobStarted,
		DeviceID: "abc",
		Name:     "Hermes MK4",
		File:     "milk-crate",
	})

	messages := held.messages()

	if len(messages) != 1 {
		t.Fatalf("%d lines were written, want 1", len(messages))
	}

	if !strings.Contains(messages[0].text, "Hermes MK4 started") {
		t.Fatalf("the line reads %q", messages[0].text)
	}

	if messages[0].device != "abc" {
		t.Fatalf("the line was written for printer %q, want abc", messages[0].device)
	}

	if noticed := held.noticed(); len(noticed) != 1 || noticed[0].device != "abc" {
		t.Fatalf("the notice reads %+v, want the printer's own message", noticed)
	}
}

// TestAnUnknownEndIsAnnouncedNowhere: the platform's `unknown` outcome has no
// message.
//
// It used to read "the print ended and the printer did not say how", on the argument
// that a power cut is not a failure and saying so was the honest thing. On this farm
// the frames mostly are not ends at all — a row per flap of the job pointer, every
// one idle and none with a start or an end — so the honest thing is silence, and the
// alarming sentence is gone with the message. What the settle leaves behind is a note
// that lets the next start of the same file read as resumed; the tests in
// attention_test.go hold that.
func TestAnUnknownEndIsAnnouncedNowhere(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{})

	held2.Announce(events.Event{
		Kind:          events.JobSettled,
		DeviceID:      "abc",
		Name:          "Hermes MK4",
		File:          "milk-crate",
		Outcome:       events.OutcomeUnknown,
		Progress:      63,
		ProgressKnown: true,
	})

	if messages := held.messages(); len(messages) != 0 {
		t.Fatalf("a settle nobody could say the end of was announced: %q", messages[0].text)
	}

	// A frame that named no outcome at all is the same fact and earns the same
	// silence: the fallback sentence that used to catch it is gone too.
	held2.Announce(events.Event{
		Kind:     events.JobSettled,
		DeviceID: "abc",
		Name:     "Hermes MK4",
		File:     "milk-crate",
	})

	if messages := held.messages(); len(messages) != 0 {
		t.Fatalf("a settle with no outcome was announced: %q", messages[0].text)
	}
}

// TestAFinishedPrintSaysHowLong is the one message most worth keeping. It names the file and how long
// the print ran, and it does not name a mass: the platform reports a length of filament at most, and
// turning millimetres into grams means assuming a diameter and a density — a figure this module would
// be inventing on a machine whose material it can only half see.
func TestAFinishedPrintSaysHowLongAndHowMuch(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{})

	held2.Announce(events.Event{
		Kind:          events.JobSettled,
		DeviceID:      "abc",
		Name:          "Hermes MK4",
		File:          "milk-crate",
		Outcome:       events.OutcomeFinished,
		Printing:      6*time.Hour + 22*time.Minute,
		PrintingKnown: true,
		Filament:      91_000,
		FilamentKnown: true,
	})

	text := held.messages()[0].text

	for _, want := range []string{"finished", "milk-crate", "6h 22m"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the message %q does not say %q", text, want)
		}
	}

	if strings.Contains(text, " g") {
		t.Fatalf("the message %q names a mass the platform did not report", text)
	}
}

// TestAFailedPrintShowsTheMachinesOwnWord keeps the firmware's vocabulary out of
// the module's: it is shown, and never branched on.
func TestAFailedPrintShowsTheMachinesOwnWord(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{})

	held2.Announce(events.Event{
		Kind:          events.JobSettled,
		DeviceID:      "abc",
		Name:          "Hermes MK4",
		File:          "dragon",
		Outcome:       events.OutcomeFailed,
		Progress:      41,
		ProgressKnown: true,
		MachineState:  "FIN_FAIL",
	})

	text := held.messages()[0].text

	if !strings.Contains(text, "failed") || !strings.Contains(text, "FIN_FAIL") {
		t.Fatalf("the message reads %q", text)
	}
}

// TestErrorsOnlyHearsAFailureAndNotAFinishedPrint is one chat's volume.
func TestErrorsOnlyHearsAFailureAndNotAFinishedPrint(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{Volume: func(int64) string { return notify.VolumeErrors }})

	held2.Announce(events.Event{Kind: events.JobSettled, DeviceID: "abc", Name: "MK4", Outcome: events.OutcomeFinished})
	held2.Announce(events.Event{Kind: events.JobSettled, DeviceID: "abc", Name: "MK4", Outcome: events.OutcomeFailed})
	held2.Announce(events.Event{Kind: events.JobStarted, DeviceID: "abc", Name: "MK4"})

	messages := held.messages()

	if len(messages) != 1 {
		t.Fatalf("%d messages reached an errors-only chat, want 1: %+v", len(messages), messages)
	}

	if !strings.Contains(messages[0].text, "failed") {
		t.Fatalf("the one message reads %q", messages[0].text)
	}
}

// TestAVolumeOfOffHearsNothing keeps the quiet chat quiet.
func TestAVolumeOfOffHearsNothing(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{Volume: func(int64) string { return notify.VolumeOff }})

	held2.Announce(events.Event{Kind: events.JobSettled, DeviceID: "abc", Name: "MK4", Outcome: events.OutcomeFailed})

	if messages := held.messages(); len(messages) != 0 {
		t.Fatalf("%d messages reached a chat that asked for none", len(messages))
	}
}

// TestAMutedPrinterIsSilent is the per-printer mute: one noisy machine does not
// cost a chat every other printer's news.
func TestAMutedPrinterIsSilent(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{
		Muted: func(_ int64, deviceID string) bool { return deviceID == "abc" },
	})

	held2.Announce(events.Event{Kind: events.JobSettled, DeviceID: "abc", Name: "MK4", Outcome: events.OutcomeFailed})
	held2.Announce(events.Event{Kind: events.JobSettled, DeviceID: "def", Name: "XL", Outcome: events.OutcomeFailed})

	messages := held.messages()

	if len(messages) != 1 || !strings.Contains(messages[0].text, "XL") {
		t.Fatalf("the mute did not hold: %+v", messages)
	}
}

// TestOnlyANeedsYouIssueIsAnnounced is the closed issue set: a dialog is a person's
// problem, and a printer that departed is a printer switched off overnight.
func TestOnlyANeedsYouIssueIsAnnounced(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{})

	held2.Announce(events.Event{
		Kind:     events.IssuesChanged,
		DeviceID: "abc",
		Name:     "MK4",
		Issues:   []events.Issue{{Reason: events.ReasonDeparted, Severity: "warning"}},
	})

	if messages := held.messages(); len(messages) != 0 {
		t.Fatalf("a departure was announced: %+v", messages)
	}

	held2.Announce(events.Event{
		Kind:     events.IssuesChanged,
		DeviceID: "abc",
		Name:     "MK4",
		Issues:   []events.Issue{{Reason: events.ReasonAwaitingOperator, Severity: "error"}},
		Dialog:   &events.Dialog{Title: "Filament runout detected", Buttons: []string{"Retry"}},
	})

	messages := held.messages()

	if len(messages) != 1 {
		t.Fatalf("%d messages for a printer that needs a person, want 1", len(messages))
	}

	if !strings.Contains(messages[0].text, "needs you") || !strings.Contains(messages[0].text, "Filament runout detected") {
		t.Fatalf("the message reads %q", messages[0].text)
	}
}

// TestAPrinterAsksForAPersonOncePerWindow is the repeat: a dialog that stays up for
// an hour is one printer asking every ten minutes, not sixty times.
func TestAPrinterAsksForAPersonOncePerWindow(t *testing.T) {
	held := &poster{}

	now := time.Now()
	clock := func() time.Time { return now }

	held2 := notifier(held, notify.Options{Now: clock})

	ask := events.Event{
		Kind:     events.IssuesChanged,
		DeviceID: "abc",
		Name:     "MK4",
		Issues:   []events.Issue{{Reason: events.ReasonAwaitingOperator, Severity: "error"}},
	}

	held2.Announce(ask)
	now = now.Add(time.Minute)
	held2.Announce(ask)

	if messages := held.messages(); len(messages) != 1 {
		t.Fatalf("%d messages within the window, want 1", len(messages))
	}

	now = now.Add(notify.AttentionRepeat)
	held2.Announce(ask)

	if messages := held.messages(); len(messages) != 2 {
		t.Fatalf("%d messages after the window, want 2", len(messages))
	}
}

// TestACatchUpIsOneLine is the rule a lost cursor earns: one sentence counting what
// ended, never one message per print dressed as news.
func TestACatchUpIsOneLine(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{})

	from := time.Date(2026, 11, 27, 2, 0, 0, 0, time.UTC)
	to := from.Add(2 * time.Hour)

	held2.CatchUp(from, to, []deviceapi.Job{
		{ID: "1", Outcome: "finished"},
		{ID: "2", Outcome: "finished"},
		{ID: "3", Outcome: "failed", DisplayName: "milk-crate"},
	})

	messages := held.messages()

	if len(messages) != 1 {
		t.Fatalf("%d messages for three prints, want 1", len(messages))
	}

	for _, want := range []string{"2 finished", "1 failed", "milk-crate", "While I was offline"} {
		if !strings.Contains(messages[0].text, want) {
			t.Fatalf("the catch-up %q does not say %q", messages[0].text, want)
		}
	}
}

// TestACatchUpWithNothingToSaySaysNothing keeps a quiet resync from earning a
// message that says nothing happened.
func TestACatchUpWithNothingToSaySaysNothing(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{})

	at := time.Now()
	held2.CatchUp(at, at.Add(time.Hour), nil)

	if messages := held.messages(); len(messages) != 0 {
		t.Fatalf("%d messages were sent for no prints", len(messages))
	}
}

// lines is the log a notifier wrote, in the order it wrote it.
type lines struct {
	mu   sync.Mutex
	held []string
}

func (l *lines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.held = append(l.held, fmt.Sprintf(format, args...))
}

func (l *lines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.held...)
}

// find is the position of the first line containing text, and -1 for none.
func (l *lines) find(text string) int {
	for index, line := range l.all() {
		if strings.Contains(line, text) {
			return index
		}
	}

	return -1
}

// count is how many lines contain text.
func (l *lines) count(text string) int {
	found := 0

	for _, line := range l.all() {
		if strings.Contains(line, text) {
			found++
		}
	}

	return found
}

// outbox is the store as internal/notify writes an undelivered message through: a
// list of rows, an id for each, and a failure a test can install.
type outbox struct {
	mu   sync.Mutex
	rows []notify.Outstanding
	next int
	// fail makes Keep refuse, which is a store that cannot be written.
	fail error
}

func (o *outbox) Keep(entry notify.Outstanding) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.fail != nil {
		return "", o.fail
	}

	o.next++
	entry.ID = fmt.Sprintf("row%d", o.next)

	o.rows = append(o.rows, entry)

	return entry.ID, nil
}

func (o *outbox) Done(id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	kept := o.rows[:0]

	for _, row := range o.rows {
		if row.ID != id {
			kept = append(kept, row)
		}
	}

	o.rows = kept

	return nil
}

// empty takes every row away, which is what a paint does once the message carrying
// them returned nil.
func (o *outbox) empty() {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.rows = nil
}

func (o *outbox) Waiting() []notify.Outstanding {
	o.mu.Lock()
	defer o.mu.Unlock()

	return append([]notify.Outstanding(nil), o.rows...)
}

// TestALineIsWrittenDownThenAskedFor is the order the durability rests on: the row is
// in the store before anything is asked to draw it, and it goes only when the paint
// that carried it returned nil.
func TestALineIsWrittenDownThenAskedFor(t *testing.T) {
	held := &poster{}
	written := &lines{}

	notified := notifier(held, notify.Options{Logf: written.logf})

	notified.Announce(events.Event{
		Kind:     events.JobSettled,
		DeviceID: "abc",
		JobID:    "job-1",
		Name:     "Hermes MK4",
		File:     "dragon",
		Outcome:  events.OutcomeFinished,
	})

	rows := held.rows().Waiting()
	if len(rows) != 1 {
		t.Fatalf("%d rows were written down, want 1", len(rows))
	}

	if rows[0].ChatID != -100 || rows[0].DeviceID != "abc" || rows[0].JobID != "job-1" || rows[0].Kind != string(events.JobSettled) {
		t.Fatalf("the row reads %+v", rows[0])
	}

	if !strings.Contains(rows[0].Text, "Hermes MK4 finished") {
		t.Fatalf("the row holds %q", rows[0].Text)
	}

	if rows[0].ID == "" {
		t.Fatal("the row has no id, so nothing can name it later")
	}

	// The window a line is held for belongs to the row, so a restart cannot lengthen
	// it and no reader has to invent one.
	if rows[0].Until.IsZero() || rows[0].Until.Sub(rows[0].CreatedAt) != notify.LineFor {
		t.Fatalf("the row lives until %s, want %s after %s", rows[0].Until, notify.LineFor, rows[0].CreatedAt)
	}

	// Nothing is sent, and the only thing asked for is that printer's message.
	if len(held.noticed()) != 1 || held.noticed()[0] != (notice{chat: -100, device: "abc"}) {
		t.Fatalf("the notice reads %+v, want one for chat -100 and printer abc", held.noticed())
	}

	if written.find("written for chat -100 and printer \"abc\"") < 0 {
		t.Fatalf("the line was not logged against its printer: %v", written.all())
	}

	// A paint carries it, and the row goes with it.
	held.delivered()

	if rows := held.rows().Waiting(); len(rows) != 0 {
		t.Fatalf("a line that a message carried is still written down: %+v", rows)
	}

	if sent, _ := notified.Counts(); sent != 1 {
		t.Fatalf("the notifier counts %d lines, want 1", sent)
	}
}

// TestALineNobodyDrewIsStillWrittenDown is the 2026-12-02 shape in its new form: the
// paint never ran, so the row is still there and the next start asks for it again.
func TestALineNobodyDrewIsStillWrittenDown(t *testing.T) {
	held := &poster{}
	written := &lines{}

	notified := notifier(held, notify.Options{Logf: written.logf})

	notified.Announce(events.Event{Kind: events.JobStarted, DeviceID: "abc", Name: "Hermes MK4"})

	if rows := held.rows().Waiting(); len(rows) != 1 {
		t.Fatalf("a line nobody drew left %d rows, want the one still waiting", len(rows))
	}

	if written.find("written for chat -100 and printer") < 0 {
		t.Fatalf("the write was not logged: %v", written.all())
	}

	if written.find("delivered") >= 0 {
		t.Fatalf("a line no message carries was logged as delivered: %v", written.all())
	}

	if failed := notified.Failed(); failed != 0 {
		t.Fatalf("the notifier counts %d failures, and nothing failed: the row is waiting", failed)
	}
}

// TestARecordOlderThanTheWindowIsDropped is the replay window: a print that
// finished four hours ago is worth saying, and one from yesterday is a line nobody is
// still waiting for.
func TestARecordOlderThanTheWindowIsDropped(t *testing.T) {
	now := time.Date(2026, 12, 2, 21, 0, 0, 0, time.UTC)

	held := &poster{}
	written := &lines{}

	box := held.rows()
	box.rows = []notify.Outstanding{
		{ID: "stale", ChatID: -100, DeviceID: "abc", Text: "✔ Hermes MK4 finished · old", Kind: string(events.JobSettled), CreatedAt: now.Add(-7 * time.Hour)},
		{ID: "fresh", ChatID: -100, DeviceID: "abc", Text: "✔ Hermes MK4 finished · new", Kind: string(events.JobSettled), CreatedAt: now.Add(-time.Hour), Until: now.Add(time.Minute)},
	}

	notified := notifier(held, notify.Options{Outbox: box, Now: func() time.Time { return now }, Logf: written.logf})

	replayed, dropped := notified.Resume()

	if replayed != 1 || dropped != 1 {
		t.Fatalf("the resume replayed %d and dropped %d, want 1 and 1", replayed, dropped)
	}

	if noticed := held.noticed(); len(noticed) != 1 || noticed[0] != (notice{chat: -100, device: "abc"}) {
		t.Fatalf("the resume asked for %+v, want the fresh line's printer alone", noticed)
	}

	if rows := box.Waiting(); len(rows) != 1 || rows[0].ID != "fresh" {
		t.Fatalf("the outbox holds %+v, want the fresh row alone", rows)
	}

	if written.find("too old to be news") < 0 {
		t.Fatalf("the drop was not logged: %v", written.all())
	}

	// The row goes when a message carries it, and not before: a resume is the ask, not
	// the delivery.
	held.delivered()

	if rows := box.Waiting(); len(rows) != 0 {
		t.Fatalf("a replayed line that a message carried is still written down: %+v", rows)
	}
}

// TestALinePastItsOwnWindowIsNotReplayed is the difference between the two windows: a
// row may be young enough to replay and still be past the five minutes it was held for,
// and a restart at midnight must not put last night's print above this morning's card.
func TestALinePastItsOwnWindowIsNotReplayed(t *testing.T) {
	now := time.Date(2026, 12, 2, 21, 0, 0, 0, time.UTC)

	box := &outbox{rows: []notify.Outstanding{
		{ID: "old", ChatID: -100, DeviceID: "abc", Text: "▶ Hermes MK4 started", CreatedAt: now.Add(-20 * time.Minute), Until: now.Add(-15 * time.Minute)},
	}}

	held := &poster{}
	written := &lines{}

	notified := notifier(held, notify.Options{Outbox: box, Now: func() time.Time { return now }, Logf: written.logf})

	replayed, dropped := notified.Resume()

	if replayed != 0 || dropped != 1 {
		t.Fatalf("the resume replayed %d and dropped %d, want none and 1", replayed, dropped)
	}

	if len(held.noticed()) != 0 {
		t.Fatalf("a line past its window was asked for: %+v", held.noticed())
	}

	if rows := box.Waiting(); len(rows) != 0 {
		t.Fatalf("a line past its window is still written down: %+v", rows)
	}
}

// TestAStoreThatCannotBeWrittenStillAsksForTheMessage is the install with no data
// directory, or one whose directory has gone read-only: the card is still redrawn, and
// the operator is told once rather than once per print.
func TestAStoreThatCannotBeWrittenStillAsksForTheMessage(t *testing.T) {
	held := &poster{}
	box := &outbox{fail: errors.New("store: write beside /var/lib/x: read-only file system")}
	written := &lines{}

	notified := notifier(held, notify.Options{Outbox: box, Logf: written.logf})

	notified.Announce(events.Event{Kind: events.JobStarted, DeviceID: "abc", Name: "MK4"})
	notified.Announce(events.Event{Kind: events.JobSettled, DeviceID: "abc", Name: "MK4", Outcome: events.OutcomeFinished})

	if noticed := held.noticed(); len(noticed) != 2 {
		t.Fatalf("%d messages were asked to redraw with the store unwritable, want 2", len(noticed))
	}

	if counted := written.count("could not be written down"); counted != 1 {
		t.Fatalf("the unwritable store was logged %d times, want once: %v", counted, written.all())
	}
}
