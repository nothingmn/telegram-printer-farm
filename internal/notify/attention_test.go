package notify_test

import (
	"errors"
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

	if written.find(`started "dragon.gcode"; nothing is said because the printer is already reported as running it`) < 0 {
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

	if written.find(`started "owl.gcode"; nothing is said because the previous start was moments ago`) < 0 {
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

// TestANeedsYouLineIsOneForThatPrinterAndItsQuestion: two different questions on one
// printer are two lines, a repeat window apart, and each names the machine's own code.
//
// The keys a person presses are the card's now, drawn by the printer's own message from
// the same reading, so this test is about the sentence and nothing else.
func TestANeedsYouLineIsOneForThatPrinterAndItsQuestion(t *testing.T) {
	tick := &clock{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}

	held := &poster{}
	notified := notifier(held, notify.Options{Now: tick.now})

	notified.Announce(needsYou("13805", "Change", "Ok", "Abort"))

	// One printer, one dialog at a time: the second frame is a different question
	// after the first was answered, which is a repeat window's width later.
	tick.at = tick.at.Add(notify.AttentionRepeat)

	notified.Announce(needsYou("13109", "Retry", "Ignore", "Abort"))

	messages := held.messages()
	if len(messages) != 2 {
		t.Fatalf("%d lines for two questions, want 2", len(messages))
	}

	for index, code := range []string{"13805", "13109"} {
		if messages[index].device != "abc" {
			t.Fatalf("line %d was written for printer %q, want abc", index, messages[index].device)
		}

		if !strings.Contains(messages[index].text, code) {
			t.Fatalf("line %d reads %q and does not name the question", index, messages[index].text)
		}
	}
}

// TestTheMachinesButtonsAreOnePayloadEach is what a key carries and what it does not:
// the index travels, the label does. A machine's label is not bounded and callback_data
// is 64 bytes, so a long label costs the key nothing and a dialog of six is dealt out
// three to a row.
func TestTheMachinesButtonsAreOnePayloadEach(t *testing.T) {
	long := strings.Repeat("This label is a whole sentence on the machine's screen ", 4)

	rows := notify.DialogKeys("ab12cd34", []string{"Retry", "", "Abort", long, "Ignore", "Change"})

	// Six labels are sent, one of them empty: five keys, three to the first row and two
	// to the second.
	if len(rows) != 2 {
		t.Fatalf("five labels came out in %d rows: %+v", len(rows), rows)
	}

	if len(rows[0]) != 3 || len(rows[1]) != 2 {
		t.Fatalf("the keys are dealt out as %d then %d, want 3 then 2", len(rows[0]), len(rows[1]))
	}

	seen := 0

	for _, row := range rows {
		if len(row) > notify.DialogPerRow {
			t.Fatalf("a row of %d keys is wider than a phone: %+v", len(row), row)
		}

		for _, key := range row {
			if len(key.CallbackData) > 64 {
				t.Fatalf("a key carries %d bytes of callback data in %q", len(key.CallbackData), key.CallbackData)
			}

			// Telegram counts a key's label in characters and not in bytes, and the
			// ellipsis an elided one ends with is three bytes.
			if runes := []rune(key.Text); len(runes) > 64 {
				t.Fatalf("a key reads %d characters: %q", len(runes), key.Text)
			}

			if strings.HasPrefix(key.CallbackData, "dq:") {
				seen++
			}
		}
	}

	if seen != 5 {
		t.Fatalf("%d of the five labels came out as dialog keys", seen)
	}

	// The empty label is skipped and the labels after it keep their own place, because
	// the place is what a press carries.
	for place, want := range []string{"dq:ab12cd34:0", "dq:ab12cd34:2", "dq:ab12cd34:3", "dq:ab12cd34:4", "dq:ab12cd34:5"} {
		held := append(rows[0], rows[1]...)
		if held[place].CallbackData != want {
			t.Fatalf("key %d carries %q, want %q", place, held[place].CallbackData, want)
		}
	}
}

// TestANeedsYouLineTakesItsWordingFromTheMachineWhenTheEventHasNone is the operator's
// report: the needs-you sentence arrived naming the dialog's code and no buttons at all,
// because this host's `issues.changed` carries the code alone. The labels are in the
// state tree, which is what DialogLabels reads, and the sentence names them so that the
// keys drawn under it say the same thing.
func TestANeedsYouLineTakesItsWordingFromTheMachineWhenTheEventHasNone(t *testing.T) {
	live := []string{"Retry", "Ignore", "Abort"}
	asked := []string{}

	held := &poster{}
	notified := notifier(held, notify.Options{DialogLabels: func(deviceID string) []string {
		asked = append(asked, deviceID)

		if deviceID != "abc" {
			return nil
		}

		return live
	}})

	notified.Announce(needsYou("13109"))

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("%d lines for a printer waiting on its sheet, want 1", len(messages))
	}

	if messages[0].device != "abc" {
		t.Fatalf("the line was written for printer %q, want abc", messages[0].device)
	}

	if len(asked) != 1 || asked[0] != "abc" {
		t.Fatalf("the machine was asked for %v, want the printer the frame named", asked)
	}

	if !strings.Contains(messages[0].text, "Retry / Ignore / Abort") {
		t.Fatalf("the sentence does not name the machine's buttons: %q", messages[0].text)
	}
}

// TestANeedsYouLineWithNoLiveLabelsNamesNobody is the printer this module has no reading
// of — a frame about a machine the watch has not reached yet. Nothing is invented: the
// line says the printer needs a person and names no button.
func TestANeedsYouLineWithNoLiveLabelsNamesNobody(t *testing.T) {
	held := &poster{}
	notified := notifier(held, notify.Options{DialogLabels: func(string) []string { return nil }})

	notified.Announce(needsYou("13109"))

	messages := held.messages()
	if len(messages) != 1 {
		t.Fatalf("%d lines, want 1", len(messages))
	}

	if !strings.Contains(messages[0].text, "needs you") {
		t.Fatalf("the line reads %q", messages[0].text)
	}

	if strings.Contains(messages[0].text, " / ") {
		t.Fatalf("a line with no buttons still names some: %q", messages[0].text)
	}
}

// TestAPrinterGoingAwayIsAMessageInAPrivateChat is the operator's report: the printer came back
// and the chat said nothing, because the line was an edit of the card and Telegram announces no
// edit. A private chat now gets a message; a group keeps the line, because a message per printer
// per wobble is a chat nobody can follow.
func TestAPrinterGoingAwayIsAMessageInAPrivateChat(t *testing.T) {
	held := &poster{}
	said := []string{}

	notified := notifier(held, notify.Options{
		Chats:   func() []int64 { return []int64{42} },
		Private: func(int64) bool { return true },
		Say: func(_ int64, text string, delivered func() error) error {
			said = append(said, text)

			if delivered != nil {
				return delivered()
			}

			return nil
		},
	})

	notified.WentQuiet("abc", "Hermes MK4", 17*time.Hour)

	if len(said) != 1 {
		t.Fatalf("%d messages were posted for a printer going quiet, want 1", len(said))
	}

	if !strings.Contains(said[0], "not reporting") || !strings.Contains(said[0], "Hermes MK4") {
		t.Fatalf("the message reads %q", said[0])
	}

	if rows := held.messages(); len(rows) != 0 {
		t.Fatalf("a private chat got %d lines as well as the message", len(rows))
	}
}

// TestAPrinterGoingAwayIsALineInAGroup holds the other half: a group's board carries the news
// in place, and nothing is posted.
func TestAPrinterGoingAwayIsALineInAGroup(t *testing.T) {
	held := &poster{}
	said := []string{}

	notified := notifier(held, notify.Options{
		Chats:   func() []int64 { return []int64{-100} },
		Private: func(int64) bool { return false },
		Say: func(_ int64, text string, delivered func() error) error {
			said = append(said, text)

			if delivered != nil {
				return delivered()
			}

			return nil
		},
	})

	notified.WentQuiet("abc", "Hermes MK4", time.Minute)

	if len(said) != 0 {
		t.Fatalf("a group got %d messages about a printer going quiet", len(said))
	}

	rows := held.messages()
	if len(rows) != 1 || !strings.Contains(rows[0].text, "not reporting") {
		t.Fatalf("the group's line reads %+v", rows)
	}
}

// TestAPrinterComingBackIsAMessageInAPrivateChat is the same rule for the return, which is the
// one the operator asked about.
func TestAPrinterComingBackIsAMessageInAPrivateChat(t *testing.T) {
	held := &poster{}
	said := []string{}

	notified := notifier(held, notify.Options{
		Chats:   func() []int64 { return []int64{42} },
		Private: func(int64) bool { return true },
		Say: func(_ int64, text string, delivered func() error) error {
			said = append(said, text)

			if delivered != nil {
				return delivered()
			}

			return nil
		},
	})

	notified.ReportingAgain("abc", "Hermes MK4")

	if len(said) != 1 || !strings.Contains(said[0], "reporting again") {
		t.Fatalf("the messages are %q", said)
	}
}

// TestAFinishedPrintIsAMessageInAPrivateChat is the rule the operator settled on 2026-12-11: every
// event is a message in a one-to-one chat, so the phone announces it and the chat keeps a log he
// can scroll back through. The contact wobble keeps its own eight-hour window; this is the news
// that is not a wobble.
func TestAFinishedPrintIsAMessageInAPrivateChat(t *testing.T) {
	held := &poster{}
	said := []string{}

	notified := notifier(held, notify.Options{
		Chats:   func() []int64 { return []int64{42} },
		Private: func(int64) bool { return true },
		Say: func(_ int64, text string, delivered func() error) error {
			said = append(said, text)

			if delivered != nil {
				return delivered()
			}

			return nil
		},
	})

	notified.Announce(finished("fence.gcode"))

	if len(said) != 1 {
		t.Fatalf("%d messages for a finished print, want 1: %q", len(said), said)
	}

	if !strings.Contains(said[0], "finished") || !strings.Contains(said[0], "fence.gcode") {
		t.Fatalf("the message reads %q", said[0])
	}

	if rows := held.messages(); len(rows) != 0 {
		t.Fatalf("a private chat got %d lines as well as the message", len(rows))
	}
}

// TestAFinishedPrintIsALineInAGroup is the other half: the board carries it in place.
func TestAFinishedPrintIsALineInAGroup(t *testing.T) {
	held := &poster{}
	said := []string{}

	notified := notifier(held, notify.Options{
		Chats:   func() []int64 { return []int64{-100} },
		Private: func(int64) bool { return false },
		Say: func(_ int64, text string, delivered func() error) error {
			said = append(said, text)

			if delivered != nil {
				return delivered()
			}

			return nil
		},
	})

	notified.Announce(finished("fence.gcode"))

	if len(said) != 0 {
		t.Fatalf("a group got %d messages for a finished print", len(said))
	}

	rows := held.messages()
	if len(rows) != 1 || !strings.Contains(rows[0].text, "finished") {
		t.Fatalf("the group's line reads %+v", rows)
	}
}

// TestAMessageKeepsItsRowUntilTelegramTakesIt is the durability a line already had, now owed to a
// message: the row goes when Telegram accepted the message, not when this process handed it to the
// send queue. A process killed in between replays it at the next start.
func TestAMessageKeepsItsRowUntilTelegramTakesIt(t *testing.T) {
	held := &poster{}

	notified := notifier(held, notify.Options{
		Chats:   func() []int64 { return []int64{42} },
		Private: func(int64) bool { return true },
		Say: func(_ int64, _ string, _ func() error) error {
			// The send queue took it and Telegram never answered.
			return errors.New("429: too many requests")
		},
	})

	notified.Announce(finished("fence.gcode"))

	rows := held.rows().Waiting()
	if len(rows) != 1 {
		t.Fatalf("%d rows are left for a message that never arrived, want 1", len(rows))
	}

	if rows[0].Text == "" || rows[0].ChatID != 42 {
		t.Fatalf("the row kept is %+v", rows[0])
	}
}
