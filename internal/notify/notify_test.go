package notify_test

import (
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
type poster struct {
	mu   sync.Mutex
	sent []message
	fail error
}

func (p *poster) Send(chatID int64, text string, markup *telegram.InlineKeyboardMarkup) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.fail != nil {
		return p.fail
	}

	p.sent = append(p.sent, message{chat: chatID, text: text, markup: markup})

	return nil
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

// TestAnUnknownEndIsNeverAFailure is the sentence the platform's `unknown` outcome
// exists for: a power cut is not a failed print, and saying it failed is a claim
// nobody made.
func TestAnUnknownEndIsNeverAFailure(t *testing.T) {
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

	messages := held.messages()

	if len(messages) != 1 {
		t.Fatalf("%d messages were sent, want 1", len(messages))
	}

	if strings.Contains(messages[0].text, "failed") {
		t.Fatalf("an unknown end was rendered as a failure: %q", messages[0].text)
	}

	if !strings.Contains(messages[0].text, "don't know how it ended") {
		t.Fatalf("the message does not say what is known: %q", messages[0].text)
	}

	if !strings.Contains(messages[0].text, "63% done") {
		t.Fatalf("the message lost the last progress: %q", messages[0].text)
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
