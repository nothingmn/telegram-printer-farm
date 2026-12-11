package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// storeLines is the store as the board reads the news through: the rows still worth
// drawing for one message, and the batch one paint carried once the edit returned.
type storeLines struct{ st *store.Store }

func (l storeLines) Pending(chatID int64, deviceID string, at time.Time) []store.Outbox {
	return l.st.Doc().LinesFor(chatID, deviceID, at)
}

func (l storeLines) Done(ids []string) error { return l.st.DropOutboxRows(ids) }

// storeOutbox is the same store as internal/notify writes a line through, so a test
// can watch a line go all the way from an event to a message. It is the two halves
// main.go wires separately.
type storeOutbox struct{ st *store.Store }

func (o storeOutbox) Keep(entry notify.Outstanding) (string, error) {
	return o.st.KeepOutbox(store.Outbox{
		ID:        entry.ID,
		ChatID:    entry.ChatID,
		DeviceID:  entry.DeviceID,
		Text:      entry.Text,
		Kind:      entry.Kind,
		JobID:     entry.JobID,
		CreatedAt: entry.CreatedAt,
		Until:     entry.Until,
	})
}

func (o storeOutbox) Done(id string) error { return o.st.DropOutboxRows([]string{id}) }

func (o storeOutbox) Waiting() []notify.Outstanding {
	held := o.st.Doc().Outbox

	out := make([]notify.Outstanding, 0, len(held))

	for _, entry := range held {
		out = append(out, notify.Outstanding{
			ID:        entry.ID,
			ChatID:    entry.ChatID,
			DeviceID:  entry.DeviceID,
			Text:      entry.Text,
			Kind:      entry.Kind,
			JobID:     entry.JobID,
			CreatedAt: entry.CreatedAt,
			Until:     entry.Until,
		})
	}

	return out
}

// markLine is the repainter as internal/notify asks for it: a line has been written for
// one printer's message, so that message is due to be painted.
type markLine struct{ repaint *Repainter }

func (m markLine) Notice(chatID int64, deviceID string) {
	m.repaint.MarkLine(chatID, deviceID)
}

// withLines gives this harness a board that draws the news above a card, and a notifier
// over the same store. It is the wiring main.go does, in the shape a test can read.
func (h *harness) withLines() (*notify.Notifier, *Repainter) {
	h.chat.Board.WithLines(storeLines{h.store})

	repainter := h.repainter()

	return notify.New(notify.Options{
		FarmName: h.chat.FarmName,
		Chats:    func() []int64 { return []int64{h.chat.ChatID} },
		Volume:   h.store.Doc().Volume,
		Muted:    h.store.Doc().Muted,
		Code:     Code,
		Now:      h.clock.now,
		Outbox:   storeOutbox{h.store},
		Logf:     h.logs.logf,
	}, markLine{repainter}), repainter
}

// paint is one repaint pass at the harness's clock, which is what the operator's five
// seconds of patience become in a test.
func paint(t *testing.T, repainter *Repainter, clock *clock) int {
	t.Helper()

	clock.advance(RepaintInterval)

	return repainter.paintDue(clock.now())
}

// TestAFullLifecycleIsOneMessagePerPrinterAndOneConsole is the test this change is
// decided by.
//
// A printer appears, a print starts, the machine asks a question, the print finishes: the
// chat must end with one message to the console and one to that printer's card, and
// nothing posted after them however many times anything moves. The count is of
// SendMessage calls, because that is the number a person sees in their chat.
func TestAFullLifecycleIsOneMessagePerPrinterAndOneConsole(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	notifier, repainter := h.withLines()

	// The console, opened the way a person opens it.
	if err := fleet(context.Background(), h.chat); err != nil {
		t.Fatalf("fleet: %v", err)
	}

	// The printer's card, opened the way a press opens it.
	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	if sends := h.sendsIn(h.chat.ChatID); sends != 2 {
		t.Fatalf("%d messages were posted for a console and a card, want 2", sends)
	}

	cardID := h.messageFor(t, h.chat.ChatID, "abc")

	// A print starts.
	notifier.Announce(events.Event{
		Kind: events.JobStarted, DeviceID: "abc", JobID: "job-1", Name: "Hermes MK4", File: "milk-crate",
	})

	// Two messages and no more: the card, and the console, which is showing the fleet
	// and so carries the line as well. Both were already posted — this is an edit of
	// each, which is what keeps the count of what a person sees in the chat at two.
	if painted := paint(t, repainter, h.clock); painted != 2 {
		t.Fatalf("a start painted %d messages, want the card and the console", painted)
	}

	// The machine asks something, and the print finishes.
	h.farm.snapshots[0].Issues = []printer.Issue{{Reason: reasonAwaitingOperator, Severity: "error"}}
	h.farm.records["abc"] = askingRecord("abc", "13109", "472729298", "Retry", "Ignore", "Abort")

	notifier.Announce(events.Event{
		Kind: events.IssuesChanged, DeviceID: "abc", Name: "Hermes MK4",
		Issues: []events.Issue{{Reason: events.ReasonAwaitingOperator, Severity: "error"}},
		Dialog: &events.Dialog{Code: "13109", Buttons: []string{"Retry", "Ignore", "Abort"}},
	})
	paint(t, repainter, h.clock)

	notifier.Announce(events.Event{
		Kind: events.JobSettled, DeviceID: "abc", JobID: "job-1", Name: "Hermes MK4",
		File: "milk-crate", Outcome: events.OutcomeFinished,
	})
	paint(t, repainter, h.clock)

	if sends := h.sendsIn(h.chat.ChatID); sends != 2 {
		t.Fatalf("%d messages were posted over a whole lifecycle, want 2: one console, one card", sends)
	}

	if id := h.messageFor(t, h.chat.ChatID, "abc"); id != cardID {
		t.Fatalf("the card moved to message %d, and it was %d", id, cardID)
	}

	if edits := h.editsTo(cardID); edits < 3 {
		t.Fatalf("the card had %d edits for three events, want at least one each", edits)
	}

	text, _ := h.drawnIn(t, cardID)

	if !strings.Contains(text, "finished") {
		t.Fatalf("the card does not carry the newest line: %q", text)
	}

	if !strings.Contains(text, "Hermes MK4 — ") {
		t.Fatalf("the card is no longer a card: %q", text)
	}
}

// TestTwoPrintersGetTwoMessagesAndEachIsEditedForItsOwn keeps the fan-out honest: a
// change to one printer is one edit to that printer's message, and the other printer's
// message is not touched at all.
func TestTwoPrintersGetTwoMessagesAndEachIsEditedForItsOwn(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.withPrinter("def", "IDLE", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the first card: %v", err)
	}

	if err := card(h.chat, Code("def")); err != nil {
		t.Fatalf("open the second card: %v", err)
	}

	first := h.messageFor(t, h.chat.ChatID, "abc")
	second := h.messageFor(t, h.chat.ChatID, "def")

	repainter := h.repainter()

	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 62, Known: true}

	repainter.Mark("abc")

	if painted := paint(t, repainter, h.clock); painted != 1 {
		t.Fatalf("one printer changing painted %d messages, want 1", painted)
	}

	if edits := h.editsTo(first); edits != 1 {
		t.Fatalf("the printer that changed had %d edits, want 1", edits)
	}

	if edits := h.editsTo(second); edits != 0 {
		t.Fatalf("the printer that did not change had %d edits", edits)
	}
}

// TestACommandEditsTheConsoleAndAPrinterChangeDoesNot is the separation the operator
// asked for, asserted in both directions on one chat that holds both messages.
func TestACommandEditsTheConsoleAndAPrinterChangeDoesNot(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	cardID := h.messageFor(t, h.chat.ChatID, "abc")
	cardEdits := h.editsTo(cardID)

	// A command, and the console it lands in. The help screen is the one that says
	// nothing about any printer, which is what makes the second half of this test mean
	// something: a fleet screen legitimately changes when a printer's progress does.
	if err := help(context.Background(), h.chat); err != nil {
		t.Fatalf("help: %v", err)
	}

	consoleID := h.messageFor(t, h.chat.ChatID, "")

	if consoleID == cardID {
		t.Fatal("the console and the card are one message")
	}

	if edits := h.editsTo(cardID); edits != cardEdits {
		t.Fatalf("a command touched the printer's message %d times", edits-cardEdits)
	}

	// And the other direction: a printer that moves repaints its card and leaves the
	// console alone.
	consoleEdits := h.editsTo(consoleID)

	repainter := h.repainter()
	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 71, Known: true}
	repainter.Mark("abc")

	if painted := paint(t, repainter, h.clock); painted != 1 {
		t.Fatalf("a printer change painted %d messages, want the card alone", painted)
	}

	if edits := h.editsTo(consoleID); edits != consoleEdits {
		t.Fatalf("a printer change rewrote the console %d times", edits-consoleEdits)
	}

	if edits := h.editsTo(cardID); edits != cardEdits+1 {
		t.Fatalf("the card had %d edits, want one more", edits-cardEdits)
	}
}

// TestANotificationEditsThePrintersMessageAndSendsNothing is the operator's accepted
// trade, asserted at the only place it can be: the message is edited, and the count of
// posted messages does not move.
func TestANotificationEditsThePrintersMessageAndSendsNothing(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	notifier, repainter := h.withLines()

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	before := h.sendsIn(h.chat.ChatID)

	notifier.Announce(events.Event{
		Kind: events.JobStarted, DeviceID: "abc", JobID: "job-1", Name: "Hermes MK4", File: "milk-crate",
	})

	if after := h.sendsIn(h.chat.ChatID); after != before {
		t.Fatalf("a notification posted a message of its own: %d, and there were %d", after, before)
	}

	paint(t, repainter, h.clock)

	if after := h.sendsIn(h.chat.ChatID); after != before {
		t.Fatalf("the paint posted a message: %d, and there were %d", after, before)
	}

	text, _ := h.drawnIn(t, h.messageFor(t, h.chat.ChatID, "abc"))

	if !strings.Contains(text, "▶ Hermes MK4 started") {
		t.Fatalf("the card does not carry the line: %q", text)
	}
}

// TestTheLineGoesWhenItsWindowPasses puts the other half of the trade on a clock: the
// line is there after the event, and gone five minutes later without a restart.
func TestTheLineGoesWhenItsWindowPasses(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	notifier, repainter := h.withLines()

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	cardID := h.messageFor(t, h.chat.ChatID, "abc")

	notifier.Announce(events.Event{
		Kind: events.JobStarted, DeviceID: "abc", JobID: "job-1", Name: "Hermes MK4", File: "milk-crate",
	})

	paint(t, repainter, h.clock)

	text, _ := h.drawnIn(t, cardID)

	if !strings.Contains(text, "started") {
		t.Fatalf("the line is not on the message the moment it happens: %q", text)
	}

	// Inside the window it stays: a repaint a minute later must not lose it.
	h.clock.advance(time.Minute)
	repainter.MarkLine(h.chat.ChatID, "abc")
	paint(t, repainter, h.clock)

	if text, _ := h.drawnIn(t, cardID); !strings.Contains(text, "started") {
		t.Fatalf("the line went inside its window: %q", text)
	}

	// Past it, the next paint drops it and the card is what is left.
	h.clock.advance(notify.LineFor)
	repainter.MarkLine(h.chat.ChatID, "abc")
	paint(t, repainter, h.clock)

	text, _ = h.drawnIn(t, cardID)

	if strings.Contains(text, "started") {
		t.Fatalf("the line is still on the message after its window: %q", text)
	}

	if !strings.Contains(text, "Hermes MK4 — ") {
		t.Fatalf("the card was lost with the line: %q", text)
	}

	if rows := h.store.Doc().Outbox; len(rows) != 0 {
		t.Fatalf("the row of a line that expired is still written down: %+v", rows)
	}
}

// TestTheConsoleCarriesTheLineWhileItShowsTheFleet is the disagreement the operator
// could see from his phone. A print started, the printer's card above carried the line,
// and the console he was actually reading — the fleet, with every printer on it — said
// nothing about it, because only one of the two messages carried the news.
//
// The console now carries the lines of every printer its screen shows, read from the same
// memory the card reads, so the two cannot tell him different things for the minutes a
// line lives.
func TestTheConsoleCarriesTheLineWhileItShowsTheFleet(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	notifier, repainter := h.withLines()

	if err := fleet(context.Background(), h.chat); err != nil {
		t.Fatalf("fleet: %v", err)
	}

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	consoleID := h.messageFor(t, h.chat.ChatID, "")
	cardID := h.messageFor(t, h.chat.ChatID, "abc")

	notifier.Announce(events.Event{
		Kind: events.JobStarted, DeviceID: "abc", JobID: "job-1", Name: "Hermes MK4", File: "milk-crate",
	})

	if painted := paint(t, repainter, h.clock); painted != 2 {
		t.Fatalf("a start painted %d messages, want the console and the card", painted)
	}

	consoleText, _ := h.drawnIn(t, consoleID)
	cardText, _ := h.drawnIn(t, cardID)

	for _, held := range []struct {
		name string
		text string
	}{{"the console", consoleText}, {"the card", cardText}} {
		if !strings.Contains(held.text, "▶ Hermes MK4 started") {
			t.Fatalf("%s does not carry the line: %q", held.name, held.text)
		}
	}

	// The console is still the fleet: the line is written above the screen, not instead
	// of it.
	if !strings.Contains(consoleText, "Hermes MK4 — ") ||
		!strings.Contains(consoleText, "Garage farm · 1 of 1 printer reporting") {
		t.Fatalf("the console is no longer the fleet: %q", consoleText)
	}

	// One line, written down once and taken up once, however many messages carry it.
	if rows := h.store.Doc().Outbox; len(rows) != 0 {
		t.Fatalf("the line is still written down after both messages drew it: %+v", rows)
	}

	// And the card does not lose it for having been the second to paint: the memory is
	// the printer's, not the message's.
	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 53, Known: true}
	repainter.Mark("abc")
	paint(t, repainter, h.clock)

	if text, _ := h.drawnIn(t, cardID); !strings.Contains(text, "▶ Hermes MK4 started") {
		t.Fatalf("the card lost the line on its next repaint: %q", text)
	}
}

// TestAPressOnTheCardsMessageDrawsThere is the rule that makes a card usable: the
// confirmation for a verb, and the sentence the verb earns, both land in the message
// whose button was pressed — never in the console.
func TestAPressOnTheCardsMessageDrawsThere(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.withLines()

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	cardID := h.messageFor(t, h.chat.ChatID, "abc")

	// The press arrives on the card's own message, which is where a Pause key is.
	h.chat.MessageID = cardID
	h.chat.Now = h.now

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask pause: %v", err)
	}

	text, keys := h.drawnIn(t, cardID)

	if !strings.Contains(text, "Pause the print on Hermes MK4?") {
		t.Fatalf("the confirmation reads %q", text)
	}

	if keys == nil || len(keys.InlineKeyboard) == 0 {
		t.Fatal("the confirmation carries no keys")
	}

	nonce := ""

	for _, row := range keys.InlineKeyboard {
		for _, key := range row {
			if verb, argument := splitCallback(key.CallbackData); verb == cbStopYes {
				nonce = argument
			}
		}
	}

	if nonce == "" {
		t.Fatalf("the confirmation carries no confirm key: %+v", keys)
	}

	sends := h.sendsIn(h.chat.ChatID)

	if err := h.chat.ConfirmVerb(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	text, _ = h.drawnIn(t, cardID)

	if !strings.Contains(text, "Pause sent") {
		t.Fatalf("the outcome reads %q", text)
	}

	if sends != h.sendsIn(h.chat.ChatID) {
		t.Fatal("a press posted a message instead of editing the card")
	}

	if _, known := h.store.Doc().ViewFor(h.chat.ChatID, ""); known {
		t.Fatal("a press on the card drew the console")
	}
}

// TestADeletedCardIsRepostedOnceAndRemembered is the message somebody swiped away: the
// next edit is refused as "message to edit not found", one replacement is posted, its id
// is remembered, and the paint after that edits the replacement.
func TestADeletedCardIsRepostedOnceAndRemembered(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	old := h.messageFor(t, h.chat.ChatID, "abc")

	h.sender.editFail = &telegram.APIError{
		Method:      "editMessageText",
		Code:        400,
		Description: "Bad Request: message to edit not found",
	}

	repainter := h.repainter()
	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 63, Known: true}
	repainter.Mark("abc")

	if painted := paint(t, repainter, h.clock); painted != 1 {
		t.Fatalf("a deleted card painted %d messages, want 1", painted)
	}

	if sends := h.sendsIn(h.chat.ChatID); sends != 2 {
		t.Fatalf("%d messages were posted, want the replacement alone", sends)
	}

	replacement := h.messageFor(t, h.chat.ChatID, "abc")

	if replacement == old {
		t.Fatalf("the card still points at the deleted message %d", old)
	}

	// The next paint edits the replacement, and posts nothing.
	h.sender.editFail = nil
	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 71, Known: true}
	repainter.Mark("abc")
	paint(t, repainter, h.clock)

	if sends := h.sendsIn(h.chat.ChatID); sends != 2 {
		t.Fatalf("%d messages were posted, want none after the replacement", sends)
	}

	if edits := h.editsTo(replacement); edits != 1 {
		t.Fatalf("the replacement had %d edits, want 1", edits)
	}

	// The fake records the attempt that failed, because it is a call that was made.
	// What matters is that nothing was drawn into the deleted message after the
	// replacement existed: the last edit of the paint went to the replacement.
	h.sender.mu.Lock()
	last := h.sender.edits[len(h.sender.edits)-1].MessageID
	h.sender.mu.Unlock()

	if last != replacement {
		t.Fatalf("the last edit went to message %d, and the card is %d", last, replacement)
	}
}

// TestAChatWithManyViewsKeepsEveryIdAcrossAReopen is the store half of one message per
// printer: a chat's console and each of its cards keep their ids through a process that
// closes the document and opens it again.
func TestAChatWithManyViewsKeepsEveryIdAcrossAReopen(t *testing.T) {
	dir := t.TempDir()

	first, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	if err := first.Update(func(doc *store.Document) error {
		if err := doc.AddChat(store.Chat{ID: -100, Title: "the garage", Kind: "group"}); err != nil {
			return err
		}

		doc.SetView(store.View{ChatID: -100, MessageID: 10, Screen: store.ScreenFleet})
		doc.SetView(store.View{ChatID: -100, MessageID: 11, Screen: store.ScreenCard, Device: "abc"})
		doc.SetView(store.View{ChatID: -100, MessageID: 12, Screen: store.ScreenCard, Device: "def"})

		return nil
	}); err != nil {
		t.Fatalf("write the views: %v", err)
	}

	second, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen the store: %v", err)
	}

	doc := second.Doc()

	for device, want := range map[string]int64{"": 10, "abc": 11, "def": 12} {
		view, known := doc.ViewFor(-100, device)
		if !known || view.MessageID != want {
			t.Fatalf("the message for %q reads %+v, want %d", device, view, want)
		}
	}

	if held := doc.ViewsFor(-100); len(held) != 3 {
		t.Fatalf("the chat holds %d messages, want three", len(held))
	}

	// Setting one does not disturb the others.
	if err := second.Update(func(doc *store.Document) error {
		doc.SetView(store.View{ChatID: -100, MessageID: 13, Screen: store.ScreenCard, Device: "abc"})

		return nil
	}); err != nil {
		t.Fatalf("replace one view: %v", err)
	}

	doc = second.Doc()

	if view, _ := doc.ViewFor(-100, ""); view.MessageID != 10 {
		t.Fatalf("the console moved to %d", view.MessageID)
	}

	if view, _ := doc.ViewFor(-100, "def"); view.MessageID != 12 {
		t.Fatalf("the other printer's message moved to %d", view.MessageID)
	}

	if view, _ := doc.ViewFor(-100, "abc"); view.MessageID != 13 {
		t.Fatalf("the printer's message did not move to 13: %+v", view)
	}
}

// TestAPrintersMessageIsPinnedOnceHoweverOftenItMoves is the other half of "pinned on
// creation": a card is repainted every few seconds for the length of a print, and a pin
// per edit would be a call per edit for a message the chat already holds at the top.
func TestAPrintersMessageIsPinnedOnceHoweverOftenItMoves(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := fleet(context.Background(), h.chat); err != nil {
		t.Fatalf("fleet: %v", err)
	}

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	cardID := h.messageFor(t, h.chat.ChatID, "abc")

	repainter := h.repainter()

	for _, progress := range []float64{51, 56, 61} {
		h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: progress, Known: true}
		repainter.Mark("abc")
		paint(t, repainter, h.clock)
	}

	if edits := h.editsTo(cardID); edits != 3 {
		t.Fatalf("three repaints made %d edits to the card, want 3", edits)
	}

	h.sender.mu.Lock()
	pins := append([]int64(nil), h.sender.pinned...)
	h.sender.mu.Unlock()

	if len(pins) != 1 || pins[0] != cardID {
		t.Fatalf("the pins were %v, want one, of the card it posted as %d", pins, cardID)
	}
}

// TestAPressOnACardWhosePrinterHasGoneDrawsInThatMessage is the card of a machine that
// has left the farm: Refresh under it, and the answer belongs where the person is
// looking rather than in the console beneath it.
func TestAPressOnACardWhosePrinterHasGoneDrawsInThatMessage(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	cardID := h.messageFor(t, h.chat.ChatID, "abc")
	sends := h.sendsIn(h.chat.ChatID)

	// The machine is out of the fleet now, which is what a printer removed from the
	// instance looks like: the reading is gone and the record is gone with it.
	h.farm.snapshots = nil
	delete(h.farm.records, "abc")

	h.chat.MessageID = cardID

	if err := refresh(h.chat); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	if sends != h.sendsIn(h.chat.ChatID) {
		t.Fatal("a press on the card of a printer that has gone posted a message")
	}

	text, _ := h.drawnIn(t, cardID)

	if !strings.Contains(text, "not one I can see any more") {
		t.Fatalf("the card reads %q", text)
	}

	if _, known := h.store.Doc().ViewFor(h.chat.ChatID, ""); known {
		t.Fatal("the sentence was drawn in the console, and the card is where the press was")
	}

	view, _ := h.store.Doc().ViewFor(h.chat.ChatID, "abc")
	if view.Screen != store.ScreenGone {
		t.Fatalf("the message is on screen %q, want the page for a printer that has gone", view.Screen)
	}
}
