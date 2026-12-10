package notify_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
)

// settledUnknown is the frame the host publishes when a printer drops into ATTENTION
// mid-print: the row it was running ends with no outcome, because nobody told it how
// the interrupted row ended.
func settledUnknown(file string) events.Event {
	return events.Event{
		Kind:          events.JobSettled,
		DeviceID:      "abc",
		Name:          "Hermes MK4",
		JobID:         "job-1",
		File:          file,
		Outcome:       events.OutcomeUnknown,
		Progress:      0,
		ProgressKnown: true,
	}
}

// started is the frame that follows once the dialog is answered and the print carries
// on.
func started(file string) events.Event {
	return events.Event{
		Kind:     events.JobStarted,
		DeviceID: "abc",
		Name:     "Hermes MK4",
		JobID:    "job-2",
		File:     file,
	}
}

// needsYou is one frame about a printer with a dialog up, carrying the buttons the
// machine itself offered.
func needsYou(code string, buttons ...string) events.Event {
	return events.Event{
		Kind:     events.IssuesChanged,
		DeviceID: "abc",
		Name:     "Hermes MK4",
		Issues:   []events.Issue{{Reason: events.ReasonAwaitingOperator, Severity: "error"}},
		Dialog:   &events.Dialog{Code: code, Buttons: buttons},
	}
}

// TestASettledFrameWhileThePrinterIsAskingIsSilent is the operator's report: one
// attention cycle produced a needs-you message, then "ended and did not say how" at 0
// percent, then a new print starting. The middle message is the alarming one and it
// describes the host's bookkeeping, not the print.
func TestASettledFrameWhileThePrinterIsAskingIsSilent(t *testing.T) {
	asking := true

	held := &poster{}
	held2 := notifier(held, notify.Options{Asking: func(string) bool { return asking }})

	held2.Announce(settledUnknown("dragon.gcode"))

	if messages := held.messages(); len(messages) != 0 {
		t.Fatalf("a settle during an attention dialog was announced %d times: %q", len(messages), messages[0].text)
	}

	// The same frame for a printer that is not asking anything is news, and it says
	// what is actually known rather than asking the reader to work it out.
	asking = false

	held2.Announce(settledUnknown("dragon.gcode"))

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("%d messages for a settle nobody suppressed, want 1", len(messages))
	}

	for _, want := range []string{"Hermes MK4", "dragon.gcode", "the print ended and the printer did not say how"} {
		if !strings.Contains(messages[0].text, want) {
			t.Fatalf("the message does not say %q: %q", want, messages[0].text)
		}
	}

	if strings.Contains(messages[0].text, "failed") {
		t.Fatalf("an unknown end was rendered as a failure: %q", messages[0].text)
	}
}

// startLineAfter runs one interruption and the start that follows it, and answers the
// line that start produced.
func startLineAfter(t *testing.T, settleFile, startFile string, wait time.Duration) string {
	t.Helper()

	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := at

	held := &poster{}
	held2 := notifier(held, notify.Options{
		Now:    func() time.Time { return now },
		Asking: func(string) bool { return true },
	})

	held2.Announce(settledUnknown(settleFile))

	now = at.Add(wait)

	held2.Announce(started(startFile))

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("one interruption produced %d messages, want the start alone", len(messages))
	}

	return messages[0].text
}

// TestAPrintThatCarriesOnReadsAsResumed is the other half of the silence: the print
// never stopped, so the start that follows the interrupted row says so.
func TestAPrintThatCarriesOnReadsAsResumed(t *testing.T) {
	line := startLineAfter(t, "dragon.gcode", "dragon.gcode", 40*time.Second)

	if !strings.Contains(line, "▲ Hermes MK4 · resumed · dragon.gcode") {
		t.Fatalf("the start reads %q, want the resumed line", line)
	}

	if strings.Contains(line, "started") {
		t.Fatalf("a print that carried on reads as a new print: %q", line)
	}
}

// TestAStartOfAnotherFileIsAStart: the note is about one file. A different file
// beginning after an interruption is a new print and says so.
func TestAStartOfAnotherFileIsAStart(t *testing.T) {
	line := startLineAfter(t, "dragon.gcode", "owl.gcode", time.Minute)

	if !strings.Contains(line, "▶ Hermes MK4 started · owl.gcode") {
		t.Fatalf("the start reads %q, want a plain start", line)
	}
}

// TestAStartLongAfterTheInterruptionIsAStart: past the window the same file is a print
// somebody queued again, and calling that a resumption would dress a fresh print up as
// the one that was interrupted.
func TestAStartLongAfterTheInterruptionIsAStart(t *testing.T) {
	line := startLineAfter(t, "dragon.gcode", "dragon.gcode", notify.ResumeAfter+time.Minute)

	if !strings.Contains(line, "started") || strings.Contains(line, "resumed") {
		t.Fatalf("a start %s after the interruption reads %q", notify.ResumeAfter, line)
	}
}

// TestARestartForgetsTheInterruption: the note is memory. A process that started after
// the interrupted row cannot say the print carried on, so it says a print started — which
// is what it knows.
func TestARestartForgetsTheInterruption(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := at

	before := &poster{}
	first := notifier(before, notify.Options{
		Now:    func() time.Time { return now },
		Asking: func(string) bool { return true },
	})

	first.Announce(settledUnknown("dragon.gcode"))

	// The process ends here, and the one that replaces it only ever sees the start.
	now = at.Add(40 * time.Second)

	after := &poster{}
	second := notifier(after, notify.Options{Now: func() time.Time { return now }})

	second.Announce(started("dragon.gcode"))

	messages := after.messages()
	if len(messages) != 1 {
		t.Fatalf("%d messages after the restart, want 1", len(messages))
	}

	if !strings.Contains(messages[0].text, "started") || strings.Contains(messages[0].text, "resumed") {
		t.Fatalf("a start after a restart reads %q", messages[0].text)
	}
}

// TestANeedsYouMessageCarriesThatDialogsButtons is the addition the operator asked
// for: the sheet question and the filament question each bring their own buttons
// because they are read from the live dialog, not because a table names them.
func TestANeedsYouMessageCarriesThatDialogsButtons(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	held := &poster{}
	held2 := notifier(held, notify.Options{Now: func() time.Time { return now }})

	held2.Announce(needsYou("13805", "Change", "Ok", "Abort"))

	// One printer, one dialog at a time: the second frame is a different question
	// after the first was answered, which is a repeat window's width later.
	now = now.Add(notify.AttentionRepeat)

	held2.Announce(needsYou("13109", "Retry", "Ignore", "Abort"))

	messages := held.messages()
	if len(messages) != 2 {
		t.Fatalf("%d messages for two questions, want 2", len(messages))
	}

	wants := [][]string{
		{"Change", "Ok", "Abort"},
		{"Retry", "Ignore", "Abort"},
	}

	for index, want := range wants {
		keys := messages[index].markup
		if keys == nil || len(keys.InlineKeyboard) == 0 {
			t.Fatalf("message %d carries no buttons", index)
		}

		row := keys.InlineKeyboard[0]
		if len(row) != len(want) {
			t.Fatalf("message %d carries %d buttons, want %d", index, len(row), len(want))
		}

		for place, label := range want {
			if row[place].Text != label {
				t.Fatalf("message %d, button %d reads %q, want %q", index, place, row[place].Text, label)
			}

			wantData := fmt.Sprintf("dq:ab12cd34:%d", place)
			if row[place].CallbackData != wantData {
				t.Fatalf("message %d, button %d carries %q, want %q", index, place, row[place].CallbackData, wantData)
			}
		}
	}
}

// TestADialogsButtonsStayInsideOnePayload is what the button carries and what it does
// not: the index travels, the label does not. A machine's label is not bounded and
// callback_data is 64 bytes, so a long label costs the button nothing and a dialog of
// six is dealt out three to a row.
func TestADialogsButtonsStayInsideOnePayload(t *testing.T) {
	held := &poster{}
	held2 := notifier(held, notify.Options{})

	long := strings.Repeat("This label is a whole sentence on the machine's screen ", 4)

	held2.Announce(needsYou("13109", "Retry", "", "Abort", long, "Ignore", "Change"))

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("%d messages, want 1", len(messages))
	}

	keys := messages[0].markup
	if keys == nil {
		t.Fatal("the message carries no buttons")
	}

	// Five labels are sent, one of them empty: five keys, three to the first row and
	// two to the second, and the card and the mute under them.
	if len(keys.InlineKeyboard) != 3 {
		t.Fatalf("five labels came out in %d rows: %+v", len(keys.InlineKeyboard), keys.InlineKeyboard)
	}

	if len(keys.InlineKeyboard[0]) != 3 || len(keys.InlineKeyboard[1]) != 2 {
		t.Fatalf("the keys are dealt out as %d then %d, want 3 then 2",
			len(keys.InlineKeyboard[0]), len(keys.InlineKeyboard[1]))
	}

	seen := 0

	for _, row := range keys.InlineKeyboard {
		if len(row) > notify.DialogPerRow {
			t.Fatalf("a row of %d keys is wider than a phone: %+v", len(row), row)
		}

		for _, key := range row {
			if len(key.CallbackData) > 64 {
				t.Fatalf("a button carries %d bytes of callback data in %q", len(key.CallbackData), key.CallbackData)
			}

			// Telegram counts a button's label in characters and not in bytes, and
			// the ellipsis an elided one ends with is three bytes.
			if runes := []rune(key.Text); len(runes) > 64 {
				t.Fatalf("a button reads %d characters: %q", len(runes), key.Text)
			}
		}
	}

	for _, key := range keys.InlineKeyboard[0] {
		if strings.HasPrefix(key.CallbackData, "dq:") {
			seen++
		}
	}

	if seen == 0 {
		t.Fatalf("the first row carries no dialog buttons: %+v", keys.InlineKeyboard[0])
	}
}
