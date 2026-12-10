package notify_test

import (
	"strings"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
)

// TestTheMessageSaysWhichFaultItIs pins the sheet case at the layer that actually sends
// to Telegram.
//
// The live proof was a wrong-filament dialog, because a sheet that is not detected cannot
// be summoned on demand. The two differ only in one row of the fault table, and this is
// that row, asserted on the sentence that leaves the process rather than on the table
// alone: a printer stuck on 13109 must arrive saying what it wants, with the number and
// the buttons, because nobody can reproduce the failure to check by hand.
func TestTheMessageSaysWhichFaultItIs(t *testing.T) {
	held := &poster{}
	bot := notifier(held, notify.Options{})

	bot.Announce(events.Event{
		Kind:     events.IssuesChanged,
		DeviceID: "07e893bb",
		Name:     "Hermes MK4",
		Issues:   []events.Issue{{Reason: events.ReasonAwaitingOperator, Severity: "error"}},
		// What an MK4 sends: a code and the buttons, and no words at all.
		Dialog: &events.Dialog{Code: "13109", Buttons: []string{"Retry", "Ignore", "Abort"}},
	})

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("%d messages for a printer waiting on its sheet, want 1", len(messages))
	}

	text := messages[0].text

	for _, want := range []string{"Hermes MK4", "needs you", "steel sheet", "13109", "Retry", "Ignore", "Abort"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the message does not say %q: %q", want, text)
		}
	}

	if strings.Contains(text, "help.prusa3d.com") {
		t.Fatalf("a code this build knows carries a link anyway: %q", text)
	}
}

// TestACodeNobodyWroteDownStillSaysSomething: the same path, one row missing.
func TestACodeNobodyWroteDownStillSaysSomething(t *testing.T) {
	held := &poster{}
	bot := notifier(held, notify.Options{})

	bot.Announce(events.Event{
		Kind:     events.IssuesChanged,
		DeviceID: "07e893bb",
		Name:     "Hermes MK4",
		Issues:   []events.Issue{{Reason: events.ReasonAwaitingOperator, Severity: "error"}},
		Dialog:   &events.Dialog{Code: "13999"},
	})

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("%d messages for an unknown attention code, want 1", len(messages))
	}

	if !strings.Contains(messages[0].text, "13999") || !strings.Contains(messages[0].text, "help.prusa3d.com/en/13999") {
		t.Fatalf("an unknown code reads %q", messages[0].text)
	}
}
