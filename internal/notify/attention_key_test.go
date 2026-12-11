package notify_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
)

func askingEvent(code string) events.Event {
	return events.Event{
		Kind:     events.IssuesChanged,
		DeviceID: "abc",
		Name:     "MK4",
		Issues:   []events.Issue{{Reason: events.ReasonAwaitingOperator, Severity: "error"}},
		Dialog:   &events.Dialog{Code: code, Buttons: []string{"Retry", "Abort"}},
	}
}

// TestASecondFaultInsideTheWindowIsStillNews is the operator's report: he cleared a
// filament mismatch, the printer raised a different fault minutes later, and Telegram
// said nothing. The repeat window was keyed on the printer, so the second question was
// swallowed by the first.
func TestASecondFaultInsideTheWindowIsStillNews(t *testing.T) {
	held := &poster{}

	now := time.Now()
	clock := func() time.Time { return now }

	bot := notifier(held, notify.Options{Now: clock})

	bot.Announce(askingEvent("13805"))
	now = now.Add(2 * time.Minute)
	bot.Announce(askingEvent("13109"))

	messages := held.messages()

	if len(messages) != 2 {
		t.Fatalf("%d messages for two different faults, want 2: %+v", len(messages), messages)
	}

	if !strings.Contains(messages[1].text, "steel sheet") {
		t.Fatalf("the second fault reads %q", messages[1].text)
	}
}

// TestTheSameFaultIsStillSaidOncePerWindow: the window is keyed on the question, and the
// operator set its length on 2026-12-11 — half an hour while the dialog is fresh, an hour after
// the first two. A sheet warning left up all evening is a handful of reminders, not sixty.
func TestTheSameFaultIsStillSaidOncePerWindow(t *testing.T) {
	held := &poster{}

	now := time.Now()
	clock := func() time.Time { return now }

	bot := notifier(held, notify.Options{Now: clock})

	bot.Announce(askingEvent("13109"))
	now = now.Add(2 * time.Minute)
	bot.Announce(askingEvent("13109"))

	if messages := held.messages(); len(messages) != 1 {
		t.Fatalf("%d messages for the same fault twice, want 1", len(messages))
	}

	now = now.Add(9 * time.Minute)
	bot.Announce(askingEvent("13109"))

	if messages := held.messages(); len(messages) != 1 {
		t.Fatalf("%d messages eleven minutes in, want still 1", len(messages))
	}

	now = now.Add(20 * time.Minute)
	bot.Announce(askingEvent("13109"))

	if messages := held.messages(); len(messages) != 2 {
		t.Fatalf("%d messages after half an hour, want a second", len(messages))
	}

	// Two hours in, the reminder stops hurrying: once an hour, not twice.
	now = now.Add(3 * time.Hour)
	bot.Announce(askingEvent("13109"))

	if messages := held.messages(); len(messages) != 3 {
		t.Fatalf("%d messages three hours in, want one more", len(messages))
	}

	now = now.Add(40 * time.Minute)
	bot.Announce(askingEvent("13109"))

	if messages := held.messages(); len(messages) != 3 {
		t.Fatalf("%d messages forty minutes later, want the hour to hold: %+v", len(messages), held.messages())
	}

	now = now.Add(25 * time.Minute)
	bot.Announce(askingEvent("13109"))

	if messages := held.messages(); len(messages) != 4 {
		t.Fatalf("%d messages once the hour passed, want one more", len(messages))
	}
}
