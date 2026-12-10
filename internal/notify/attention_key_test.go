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

// TestTheSameFaultIsStillSaidOncePerWindow: the window is not gone, it is just keyed on
// the question now. A sheet warning that stays up for an hour is one message every ten
// minutes, not sixty.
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

	if messages := held.messages(); len(messages) != 2 {
		t.Fatalf("%d messages after the window passed, want 2", len(messages))
	}
}
