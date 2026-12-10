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
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// message is one thing a notifier asked to send.
type message struct {
	chat   int64
	text   string
	markup *telegram.InlineKeyboardMarkup
}

// poster records what a notifier sent. It has no edit at all, which is the point:
// a notification is a message that stays, never a board that is rewritten.
//
// The receipts are kept rather than called: the enqueue answering is not the send
// answering, and a test that wants to see what the log says after a delivery calls
// answer the way a queue would — after Send returned.
type poster struct {
	mu       sync.Mutex
	sent     []message
	fail     error
	receipts []func(error)
}

func (p *poster) Send(chatID int64, text string, markup *telegram.InlineKeyboardMarkup, receipt func(error)) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.fail != nil {
		return p.fail
	}

	p.sent = append(p.sent, message{chat: chatID, text: text, markup: markup})

	if receipt != nil {
		p.receipts = append(p.receipts, receipt)
	}

	return nil
}

// answer calls every receipt this poster holds, as the queue does once its send
// has returned.
func (p *poster) answer(err error) {
	p.mu.Lock()
	held := make([]func(error), len(p.receipts))
	copy(held, p.receipts)
	p.receipts = nil
	p.mu.Unlock()

	for _, receipt := range held {
		receipt(err)
	}
}

func (p *poster) messages() []message {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]message(nil), p.sent...)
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

	return notify.New(options, p)
}

// TestAStartedPrintIsOneMessageWithTwoButtons is the shape the operator asked for:
// a message of its own, and a way back into the board from it.
func TestAStartedPrintIsOneMessageWithTwoButtons(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{})

	held2.Announce(events.Event{
		Kind:     events.JobStarted,
		DeviceID: "abc",
		Name:     "Hermes MK4",
		File:     "milk-crate",
	})

	messages := held.messages()

	if len(messages) != 1 {
		t.Fatalf("%d messages were sent, want 1", len(messages))
	}

	if !strings.Contains(messages[0].text, "Hermes MK4 started") {
		t.Fatalf("the message reads %q", messages[0].text)
	}

	keys := messages[0].markup
	if keys == nil || len(keys.InlineKeyboard) != 1 || len(keys.InlineKeyboard[0]) != 2 {
		t.Fatalf("the notification carries %+v, want two buttons on one row", keys)
	}

	if keys.InlineKeyboard[0][0].CallbackData != "c:ab12cd34" {
		t.Fatalf("the card button carries %q", keys.InlineKeyboard[0][0].CallbackData)
	}

	if keys.InlineKeyboard[0][1].Text != "Mute this printer" {
		t.Fatalf("the second button reads %q", keys.InlineKeyboard[0][1].Text)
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

// TestAFinishedPrintSaysHowLongAndHowMuch is the one message most worth keeping.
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

	for _, want := range []string{"finished", "6h 22m", "about 271 g"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the message %q does not say %q", text, want)
		}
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

// TestAnUnqueueableNotificationIsLoggedNotPanicked keeps a full queue from taking
// the watch down with it.
func TestAnUnqueueableNotificationIsLoggedNotPanicked(t *testing.T) {
	held := &poster{fail: telegram.ErrQueueFull}

	logged := 0

	held2 := notifier(held, notify.Options{Logf: func(string, ...any) { logged++ }})

	held2.Announce(events.Event{Kind: events.JobStarted, DeviceID: "abc", Name: "MK4"})

	if logged != 1 {
		t.Fatalf("%d log lines for one undeliverable message, want 1", logged)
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

func (o *outbox) Waiting() []notify.Outstanding {
	o.mu.Lock()
	defer o.mu.Unlock()

	return append([]notify.Outstanding(nil), o.rows...)
}

// TestANotificationIsQueuedThenDeliveredAndWrittenDown is the honesty the operator
// asked for: a message accepted by the queue is in the queue and not in a chat, it
// is written down before it is handed over, and only the send answering nil earns
// the word delivered.
func TestANotificationIsQueuedThenDeliveredAndWrittenDown(t *testing.T) {
	held := &poster{}
	box := &outbox{}
	written := &lines{}

	held2 := notifier(held, notify.Options{Outbox: box, Logf: written.logf})

	held2.Announce(events.Event{
		Kind:     events.JobSettled,
		DeviceID: "abc",
		JobID:    "job-1",
		Name:     "Hermes MK4",
		File:     "dragon",
		Outcome:  events.OutcomeFinished,
	})

	rows := box.Waiting()
	if len(rows) != 1 {
		t.Fatalf("%d rows were written down, want 1", len(rows))
	}

	if rows[0].ChatID != -100 || rows[0].JobID != "job-1" || rows[0].Kind != string(events.JobSettled) {
		t.Fatalf("the row reads %+v", rows[0])
	}

	if !strings.Contains(rows[0].Text, "Hermes MK4 finished") {
		t.Fatalf("the row holds %q", rows[0].Text)
	}

	if rows[0].ID == "" {
		t.Fatal("the row has no id, so nothing can name it later")
	}

	// Queued is as far as this goes: the enqueue answered, the send has not.
	if written.find("queued for chat -100:") < 0 {
		t.Fatalf("the queue taking the message was not logged: %v", written.all())
	}

	if written.find("delivered to chat") >= 0 {
		t.Fatalf("a message still in the queue was logged as delivered: %v", written.all())
	}

	if written.count("sent to chat") != 0 {
		t.Fatalf("the log still says sent for a queued message: %v", written.all())
	}

	// The queue now runs the send, and it works.
	held.answer(nil)

	if rows := box.Waiting(); len(rows) != 0 {
		t.Fatalf("a delivered message is still written down: %+v", rows)
	}

	queued, delivered := written.find("queued for chat -100:"), written.find("delivered to chat -100:")
	if delivered < 0 {
		t.Fatalf("the delivery was not logged: %v", written.all())
	}

	if queued > delivered {
		t.Fatalf("the log says delivered before queued: %v", written.all())
	}

	if sent, _ := held2.Counts(); sent != 1 {
		t.Fatalf("the notifier counts %d delivered, want 1", sent)
	}
}

// TestADeliveryThatFailedKeepsTheMessage is the 2026-12-02 incident in one
// assertion: Telegram refused with a rate limit, the message stayed written down,
// and nothing claimed it had arrived.
func TestADeliveryThatFailedKeepsTheMessage(t *testing.T) {
	held := &poster{}
	box := &outbox{}
	written := &lines{}

	held2 := notifier(held, notify.Options{Outbox: box, Logf: written.logf})

	held2.Announce(events.Event{Kind: events.JobStarted, DeviceID: "abc", Name: "Hermes MK4"})

	held.answer(errors.New("429 too many requests: retry after 11526"))

	rows := box.Waiting()
	if len(rows) != 1 {
		t.Fatalf("a refused message left %d rows, want the one still waiting", len(rows))
	}

	if written.find("could not deliver to chat -100:") < 0 {
		t.Fatalf("the refusal was not logged: %v", written.all())
	}

	if written.find("delivered to chat") >= 0 {
		t.Fatalf("a refused message was logged as delivered: %v", written.all())
	}

	if sent, _ := held2.Counts(); sent != 0 {
		t.Fatalf("the notifier counts %d delivered, want none", sent)
	}

	if failed := held2.Failed(); failed != 1 {
		t.Fatalf("the notifier counts %d failures, want 1", failed)
	}
}

// TestARecordOlderThanTheWindowIsDropped is the replay window: a print that
// finished four hours ago is worth saying, and one from yesterday is a message
// nobody is still waiting for.
func TestARecordOlderThanTheWindowIsDropped(t *testing.T) {
	now := time.Date(2026, 12, 2, 21, 0, 0, 0, time.UTC)

	box := &outbox{rows: []notify.Outstanding{
		{ID: "stale", ChatID: -100, Text: "✔ Hermes MK4 finished · old", Kind: string(events.JobSettled), CreatedAt: now.Add(-7 * time.Hour)},
		{ID: "fresh", ChatID: -100, Text: "✔ Hermes MK4 finished · new", Kind: string(events.JobSettled), CreatedAt: now.Add(-time.Hour)},
	}}

	held := &poster{}
	written := &lines{}

	held2 := notifier(held, notify.Options{Outbox: box, Now: func() time.Time { return now }, Logf: written.logf})

	replayed, dropped := held2.Resume()

	if replayed != 1 || dropped != 1 {
		t.Fatalf("the resume replayed %d and dropped %d, want 1 and 1", replayed, dropped)
	}

	messages := held.messages()
	if len(messages) != 1 || !strings.Contains(messages[0].text, "new") {
		t.Fatalf("the resume sent %+v, want the fresh message alone", messages)
	}

	if rows := box.Waiting(); len(rows) != 1 || rows[0].ID != "fresh" {
		t.Fatalf("the outbox holds %+v, want the fresh row alone", rows)
	}

	if written.find("too old to be news") < 0 {
		t.Fatalf("the drop was not logged: %v", written.all())
	}

	// And the replayed message still has to be delivered before its row goes.
	held.answer(nil)

	if rows := box.Waiting(); len(rows) != 0 {
		t.Fatalf("a delivered replay is still written down: %+v", rows)
	}
}

// TestAStoreThatCannotBeWrittenStillSends is the install with no data directory, or
// one whose directory has gone read-only: the notification goes anyway, and the
// operator is told once rather than once per print.
func TestAStoreThatCannotBeWrittenStillSends(t *testing.T) {
	held := &poster{}
	box := &outbox{fail: errors.New("store: write beside /var/lib/x: read-only file system")}
	written := &lines{}

	held2 := notifier(held, notify.Options{Outbox: box, Logf: written.logf})

	held2.Announce(events.Event{Kind: events.JobStarted, DeviceID: "abc", Name: "MK4"})
	held2.Announce(events.Event{Kind: events.JobSettled, DeviceID: "abc", Name: "MK4", Outcome: events.OutcomeFinished})

	if messages := held.messages(); len(messages) != 2 {
		t.Fatalf("%d messages went with the store unwritable, want 2", len(messages))
	}

	if counted := written.count("could not be written down"); counted != 1 {
		t.Fatalf("the unwritable store was logged %d times, want once: %v", counted, written.all())
	}
}
