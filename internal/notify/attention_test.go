package notify_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
)

// settledUnknown is the frame the host publishes for a row it closed without being
// told how it ended: the row it was running when a printer dropped into ATTENTION,
// and every row it writes when the job pointer flaps.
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

// finished is a print that really ended, which is the frame that frees a printer.
func finished(file string) events.Event {
	return events.Event{
		Kind:     events.JobSettled,
		DeviceID: "abc",
		Name:     "Hermes MK4",
		JobID:    "job-1",
		File:     file,
		Outcome:  events.OutcomeFinished,
	}
}

// started is the frame that a print beginning publishes.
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
// machine itself offered — and none at all when the frame carries a code alone,
// which is what this host publishes.
func needsYou(code string, buttons ...string) events.Event {
	return events.Event{
		Kind:     events.IssuesChanged,
		DeviceID: "abc",
		Name:     "Hermes MK4",
		Issues:   []events.Issue{{Reason: events.ReasonAwaitingOperator, Severity: "error"}},
		Dialog:   &events.Dialog{Code: code, Buttons: buttons},
	}
}

// clock is a notifier's notion of now, moved by a test.
type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

// TestAnUnknownSettleIsAnnouncedNowhere is the operator's report, answered by
// deleting the message rather than rewording it.
//
// Ten rows were seen for one printer in a day, six of them the same five-hour file
// alternating with an eight-minute one, every one of them idle with no start, no end
// and no outcome. Each of those rows used to earn a line naming whichever file the
// printer's pointer happened to hold, so the chat carried a stream of contradictory
// statements about a print that was still running. Nothing is announced now, with a
// dialog up or without one, and the printer's running file survives both: the last
// start in this test is silenced because the printer is still reported as running
// that file, which can only be true if the settle left it alone.
func TestAnUnknownSettleIsAnnouncedNowhere(t *testing.T) {
	held := &poster{}
	written := &lines{}
	tick := &clock{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}

	bot := notifier(held, notify.Options{Now: tick.now, Logf: written.logf})

	bot.Announce(started("dragon.gcode"))

	// The flap between two real prints, with nothing up on the machine.
	tick.at = tick.at.Add(10 * time.Second)
	bot.Announce(settledUnknown("dragon.gcode"))

	// And the interrupted print, with a dialog up, which used to be the case this
	// suppression was written for and is now no different from any other.
	bot.Announce(needsYou("13109", "Retry", "Ignore", "Abort"))

	tick.at = tick.at.Add(10 * time.Second)
	bot.Announce(settledUnknown("dragon.gcode"))

	// The pointer moving to another file is the flap's other half.
	tick.at = tick.at.Add(10 * time.Second)
	bot.Announce(started("owl.gcode"))

	// And the file the printer never stopped printing is still the one it is
	// reported as running.
	tick.at = tick.at.Add(10 * time.Second)
	bot.Announce(started("dragon.gcode"))

	messages := held.messages()
	if len(messages) != 2 {
		t.Fatalf("%d messages for a start and a dialog, want 2: %+v", len(messages), messages)
	}

	for _, one := range messages {
		for _, gone := range []string{"did not say how", "? Hermes MK4"} {
			if strings.Contains(one.text, gone) {
				t.Fatalf("a settle with no outcome was announced: %q", one.text)
			}
		}
	}

	if written.find("already reported as running it") < 0 {
		t.Fatalf("the settle did not leave the printer running the file it was on: %v", written.all())
	}

	if written.count("with no outcome; nothing is announced") != 2 {
		t.Fatalf("the two settles were not both noted: %v", written.all())
	}
}

// TestASecondStartOfTheSameFileIsSilent is the duplicate a resumed stream produces:
// the same print, announced once. Three minutes is past the flap window on purpose,
// so the running file is the only thing that can be silencing it.
func TestASecondStartOfTheSameFileIsSilent(t *testing.T) {
	held := &poster{}
	written := &lines{}
	tick := &clock{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}

	bot := notifier(held, notify.Options{Now: tick.now, Logf: written.logf})

	bot.Announce(started("dragon.gcode"))

	tick.at = tick.at.Add(3 * time.Minute)
	bot.Announce(started("dragon.gcode"))

	if messages := held.messages(); len(messages) != 1 {
		t.Fatalf("%d messages for one print starting twice, want 1: %+v", len(messages), messages)
	}

	if written.find(`started "dragon.gcode"; nothing is announced because the printer is already reported as running it`) < 0 {
		t.Fatalf("the second start was not logged as the same print still going: %v", written.all())
	}
}

// TestAStartOfAnotherFileMomentsLaterIsThePointerFlapping is the flap itself: two
// files trading places inside two minutes is one printer's job pointer moving, not
// two prints. The same start past the window is a print somebody queued.
func TestAStartOfAnotherFileMomentsLaterIsThePointerFlapping(t *testing.T) {
	held := &poster{}
	written := &lines{}
	tick := &clock{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}

	bot := notifier(held, notify.Options{Now: tick.now, Logf: written.logf})

	bot.Announce(started("dragon.gcode"))

	tick.at = tick.at.Add(time.Minute)
	bot.Announce(started("owl.gcode"))

	if messages := held.messages(); len(messages) != 1 {
		t.Fatalf("%d messages for a pointer flap, want the first start alone: %+v", len(messages), messages)
	}

	if written.find(`started "owl.gcode"; nothing is announced because the previous start was moments ago`) < 0 {
		t.Fatalf("the flap was not logged: %v", written.all())
	}

	tick.at = tick.at.Add(notify.FlapWindow)
	bot.Announce(started("owl.gcode"))

	messages := held.messages()
	if len(messages) != 2 {
		t.Fatalf("%d messages after the window, want 2", len(messages))
	}

	if !strings.Contains(messages[1].text, "▶ Hermes MK4 started · owl.gcode") {
		t.Fatalf("the start past the window reads %q", messages[1].text)
	}
}

// TestAFinishedPrintFreesThePrinterForTheNextStart: a real end is what a start is
// measured against, so a print that finished frees the printer however soon the next
// one begins. A person who re-slices a file and starts it again is not a flap.
func TestAFinishedPrintFreesThePrinterForTheNextStart(t *testing.T) {
	held := &poster{}
	tick := &clock{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}

	bot := notifier(held, notify.Options{Now: tick.now})

	bot.Announce(started("dragon.gcode"))
	bot.Announce(finished("dragon.gcode"))

	tick.at = tick.at.Add(30 * time.Second)
	bot.Announce(started("dragon.gcode"))

	messages := held.messages()
	if len(messages) != 3 {
		t.Fatalf("%d messages for a start, a finish and a start, want 3: %+v", len(messages), messages)
	}

	if !strings.Contains(messages[1].text, "finished") {
		t.Fatalf("the finish reads %q", messages[1].text)
	}

	if !strings.Contains(messages[2].text, "▶ Hermes MK4 started · dragon.gcode") {
		t.Fatalf("the start after a real finish reads %q", messages[2].text)
	}
}

// startLineAfter runs one interruption and the start that follows it, and answers the
// line that start produced.
func startLineAfter(t *testing.T, settleFile, startFile string, wait time.Duration) string {
	t.Helper()

	tick := &clock{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}

	held := &poster{}
	bot := notifier(held, notify.Options{Now: tick.now})

	bot.Announce(settledUnknown(settleFile))

	tick.at = tick.at.Add(wait)

	bot.Announce(started(startFile))

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("one interruption produced %d messages, want the start alone", len(messages))
	}

	return messages[0].text
}

// TestAPrintThatCarriesOnReadsAsResumed is the point of keeping the note: the print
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
	line := startLineAfter(t, "dragon.gcode", "dragon.gcode", notify.ResumeAfter+notify.FlapWindow)

	if !strings.Contains(line, "started") || strings.Contains(line, "resumed") {
		t.Fatalf("a start %s after the interruption reads %q", notify.ResumeAfter, line)
	}
}

// TestARestartForgetsTheInterruption: the note is memory. A process that started after
// the interrupted row cannot say the print carried on, so it says a print started —
// which is what it knows.
func TestARestartForgetsTheInterruption(t *testing.T) {
	tick := &clock{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}

	before := &poster{}
	first := notifier(before, notify.Options{Now: tick.now})

	first.Announce(settledUnknown("dragon.gcode"))

	// The process ends here, and the one that replaces it only ever sees the start.
	tick.at = tick.at.Add(40 * time.Second)

	after := &poster{}
	second := notifier(after, notify.Options{Now: tick.now})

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
	tick := &clock{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}

	held := &poster{}
	bot := notifier(held, notify.Options{Now: tick.now})

	bot.Announce(needsYou("13805", "Change", "Ok", "Abort"))

	// One printer, one dialog at a time: the second frame is a different question
	// after the first was answered, which is a repeat window's width later.
	tick.at = tick.at.Add(notify.AttentionRepeat)

	bot.Announce(needsYou("13109", "Retry", "Ignore", "Abort"))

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

// TestANeedsYouMessageTakesItsButtonsFromTheMachineWhenTheEventHasNone is the second
// half of the operator's report: the needs-you message arrived with the dialog's code
// and no buttons at all, because this host's `issues.changed` carries the code alone.
// The buttons are in the state tree, which is what DialogLabels reads, and they come
// out in the machine's order with the payloads a press already understands.
func TestANeedsYouMessageTakesItsButtonsFromTheMachineWhenTheEventHasNone(t *testing.T) {
	live := []string{"Retry", "Ignore", "Abort"}
	asked := []string{}

	held := &poster{}
	bot := notifier(held, notify.Options{DialogLabels: func(deviceID string) []string {
		asked = append(asked, deviceID)

		if deviceID != "abc" {
			return nil
		}

		return live
	}})

	bot.Announce(needsYou("13109"))

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("%d messages for a printer waiting on its sheet, want 1", len(messages))
	}

	if len(asked) != 1 || asked[0] != "abc" {
		t.Fatalf("the machine was asked for %v, want the printer the frame named", asked)
	}

	keys := messages[0].markup
	if keys == nil || len(keys.InlineKeyboard) != 2 {
		t.Fatalf("the message carries %+v, want the machine's row and the card's", keys)
	}

	row := keys.InlineKeyboard[0]
	if len(row) != len(live) {
		t.Fatalf("the machine offers %d buttons and the message carries %d", len(live), len(row))
	}

	for place, label := range live {
		if row[place].Text != label {
			t.Fatalf("button %d reads %q, want %q", place, row[place].Text, label)
		}

		want := fmt.Sprintf("dq:ab12cd34:%d", place)
		if row[place].CallbackData != want {
			t.Fatalf("button %d carries %q, want %q", place, row[place].CallbackData, want)
		}

		if len(row[place].CallbackData) > 64 {
			t.Fatalf("button %d carries %d bytes of callback data", place, len(row[place].CallbackData))
		}
	}

	// The sentence and the keys are one decision: what the message shows as buttons
	// is what it names.
	if !strings.Contains(messages[0].text, "Retry / Ignore / Abort") {
		t.Fatalf("the sentence does not name the machine's buttons: %q", messages[0].text)
	}
}

// TestANeedsYouMessageWithNoLiveButtonsKeepsTheCardAndTheMute is the printer this
// module has no reading of — a frame about a machine the watch has not reached yet.
// Nothing is invented: the message keeps the two keys it always had.
func TestANeedsYouMessageWithNoLiveButtonsKeepsTheCardAndTheMute(t *testing.T) {
	held := &poster{}
	bot := notifier(held, notify.Options{DialogLabels: func(string) []string { return nil }})

	bot.Announce(needsYou("13109"))

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("%d messages, want 1", len(messages))
	}

	keys := messages[0].markup
	if keys == nil || len(keys.InlineKeyboard) != 1 || len(keys.InlineKeyboard[0]) != 2 {
		t.Fatalf("the message carries %+v, want the card and the mute on one row", keys)
	}

	if keys.InlineKeyboard[0][0].CallbackData != "c:ab12cd34" {
		t.Fatalf("the card key carries %q", keys.InlineKeyboard[0][0].CallbackData)
	}

	if keys.InlineKeyboard[0][1].CallbackData != "mt:ab12cd34" {
		t.Fatalf("the mute key carries %q", keys.InlineKeyboard[0][1].CallbackData)
	}

	if strings.Contains(messages[0].text, " / ") {
		t.Fatalf("a message with no buttons still names some: %q", messages[0].text)
	}
}

// TestADialogsButtonsStayInsideOnePayload is what the button carries and what it does
// not: the index travels, the label does. A machine's label is not bounded and
// callback_data is 64 bytes, so a long label costs the button nothing and a dialog of
// six is dealt out three to a row.
func TestADialogsButtonsStayInsideOnePayload(t *testing.T) {
	held := &poster{}
	bot := notifier(held, notify.Options{})

	long := strings.Repeat("This label is a whole sentence on the machine's screen ", 4)

	bot.Announce(needsYou("13109", "Retry", "", "Abort", long, "Ignore", "Change"))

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
