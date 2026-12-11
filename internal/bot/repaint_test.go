package bot

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// TestAPrintersChangeRepaintsTheMessageThatShowsIt is the defect the operator
// measured: a card was only ever painted from a handler, so a print that moved
// under it left the numbers frozen, and the message had to be asked again by
// pressing something on it.
func TestAPrintersChangeRepaintsTheMessageThatShowsIt(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	if len(h.sender.posted) != 1 {
		t.Fatalf("opening the card posted %d messages, want 1", len(h.sender.posted))
	}

	repainter := h.repainter()

	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 62, Known: true}

	reads, edits := h.farm.readCount(), len(h.sender.edits)

	repainter.Mark("abc")

	if h.farm.readCount() != reads {
		t.Fatal("marking a printer read it: a mark is not a paint, and it runs on the callback that made it")
	}

	if len(h.sender.edits) != edits {
		t.Fatal("marking a printer edited a message: a mark must only mark")
	}

	h.clock.advance(RepaintInterval)

	if painted := repainter.paintDue(h.clock.now()); painted != 1 {
		t.Fatalf("one changed printer painted %d chats, want 1", painted)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "62%") {
		t.Fatalf("the repainted card reads %q, want the progress it has now", text)
	}

	if len(h.sender.posted) != 1 {
		t.Fatalf("the repaint posted a second message: %d messages in this chat", len(h.sender.posted))
	}

	if len(h.sender.edits) != 1 || h.sender.edits[0].MessageID != 1 {
		t.Fatalf("the repaint edited %+v, want the message the card was posted as", h.sender.edits)
	}
}

// TestARepaintIsRateLimitedToOneIntervalInAChat is the ceiling: a print reporting
// every two seconds, or a burst of events, is still at most one edit a second per
// chat, so the board is never the reason Telegram refuses an edit.
func TestARepaintIsRateLimitedToOneIntervalInAChat(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	repainter := h.repainter()
	h.clock.advance(RepaintInterval)

	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 51, Known: true}
	repainter.Mark("abc")

	if painted := repainter.paintDue(h.clock.now()); painted != 1 {
		t.Fatalf("the first change painted %d chats, want 1", painted)
	}

	// A burst inside the same second is coalesced into nothing: the next paint is
	// not due yet.
	for progress := 52; progress < 60; progress++ {
		h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: float64(progress), Known: true}
		repainter.Mark("abc")
	}

	if painted := repainter.paintDue(h.clock.now()); painted != 0 {
		t.Fatalf("%d chats were painted inside the same interval", painted)
	}

	h.clock.advance(RepaintInterval)

	if painted := repainter.paintDue(h.clock.now()); painted != 1 {
		t.Fatalf("changes a minute apart painted %d chats, want 1", painted)
	}

	if edits := h.editsIn(h.chat.ChatID); edits != 2 {
		t.Fatalf("%d edits reached the chat, want 2: one per interval at most", edits)
	}
}

// TestARepaintThatWouldDrawTheSameBytesIsNotSent is the other half of the storm
// rule: when the picture has not moved, nothing is sent — no edit that Telegram
// would refuse as "not modified", and no second message. The printer is still
// read, because that is how a screen knows its picture has not moved.
func TestARepaintThatWouldDrawTheSameBytesIsNotSent(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	repainter := h.repainter()
	edits, posted := len(h.sender.edits), len(h.sender.posted)

	repainter.Mark("abc")
	h.clock.advance(RepaintInterval)

	if painted := repainter.paintDue(h.clock.now()); painted != 1 {
		t.Fatalf("the repaint took %d chats, want 1", painted)
	}

	if len(h.sender.edits) != edits {
		t.Fatalf("an unchanged card was edited %d times", len(h.sender.edits)-edits)
	}

	if len(h.sender.posted) != posted {
		t.Fatal("an unchanged card was posted as a new message")
	}
}

// TestOnlyTheChatsThatShowThePrinterRepaint is the fan-out rule: a card of that
// printer and the fleet board that carries its line are repainted, and a card of
// another printer is left alone.
func TestOnlyTheChatsThatShowThePrinterRepaint(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.withPrinter("def", "IDLE", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	const (
		fleetChat = -200
		otherChat = -201
	)

	err := h.store.Update(func(doc *store.Document) error {
		// Both chats are ones this bot speaks in; the rule is that a chat nobody
		// bound is never painted, so binding them is part of the fixture.
		for _, id := range []int64{fleetChat, otherChat} {
			if err := doc.AddChat(store.Chat{ID: id, Kind: "group"}); err != nil {
				return err
			}
		}

		doc.SetView(store.View{ChatID: fleetChat, MessageID: 9, Screen: store.ScreenFleet})
		doc.SetView(store.View{ChatID: otherChat, MessageID: 10, Screen: store.ScreenCard, Device: "def"})

		return nil
	})
	if err != nil {
		t.Fatalf("write the other views: %v", err)
	}

	repainter := h.repainter()
	h.clock.advance(RepaintInterval)

	h.farm.snapshots[0].Name = "Hermes MK4 renamed"
	repainter.Mark("abc")

	if painted := repainter.paintDue(h.clock.now()); painted != 2 {
		t.Fatalf("a change reached %d chats, want the card and the fleet board", painted)
	}

	if edits := h.editsIn(h.chat.ChatID); edits != 1 {
		t.Fatalf("the card of the printer that changed had %d edits, want 1", edits)
	}

	if edits := h.editsIn(fleetChat); edits != 1 {
		t.Fatalf("the fleet board had %d edits, want 1", edits)
	}

	if edits := h.editsIn(otherChat); edits != 0 {
		t.Fatalf("a card of another printer was repainted %d times", edits)
	}
}

// TestACardWhosePrinterHasLeftTheFarmPaintsTheGonePage is the screen for a machine
// that is no longer there: the card does not stay frozen on a printer that has
// been deleted from the farm, it says so and offers the fleet.
func TestACardWhosePrinterHasLeftTheFarmPaintsTheGonePage(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.withPrinter("def", "IDLE", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	repainter := h.repainter()

	// The printer is deleted from the farm, and the fleet is not empty: an empty
	// fleet is a start that has not read yet, which is a different thing.
	h.farm.snapshots = h.farm.snapshots[1:]
	h.clock.advance(RepaintInterval)
	repainter.Mark("abc")

	if painted := repainter.paintDue(h.clock.now()); painted != 1 {
		t.Fatalf("a deleted printer painted %d chats, want 1", painted)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "not one I can see any more") {
		t.Fatalf("the card of a deleted printer reads %q", text)
	}
}

// TestTheTelemetryScanFindsTheReadingsThatMoved is the lane the board is most
// often repainted from: every printer's reading is compared with the one the
// screens last drew, and only the ones that moved are marked.
func TestTheTelemetryScanFindsTheReadingsThatMoved(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	repainter := h.repainter()

	// The first comparison is a baseline: a board that was open when the process
	// restarted is showing what it showed before, so every printer is marked once.
	if moved := repainter.scanOnce(); len(moved) != 1 || moved[0] != "abc" {
		t.Fatalf("the first comparison marked %v, want the whole fleet once", moved)
	}

	if moved := repainter.scanOnce(); len(moved) != 0 {
		t.Fatalf("a reading that did not move marked %v", moved)
	}

	// A tenth of a percent is a change no screen shows, so it is not a change.
	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 47.1, Known: true}

	if moved := repainter.scanOnce(); len(moved) != 0 {
		t.Fatalf("a progress no screen rounds differently marked %v", moved)
	}

	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 52, Known: true}

	if moved := repainter.scanOnce(); len(moved) != 1 || moved[0] != "abc" {
		t.Fatalf("a progress that moved marked %v, want the printer", moved)
	}

	// The printer has left the farm: its card is of something that is gone.
	h.farm.snapshots = nil

	if moved := repainter.scanOnce(); len(moved) != 1 || moved[0] != "abc" {
		t.Fatalf("a printer that left the farm marked %v, want its id", moved)
	}
}

// TestAStartThatHasNotReadAnythingMarksNothing is the rule that keeps a restart
// from painting every card with "that printer is not one I can see any more": an
// empty fleet is not a fleet whose printers have gone.
func TestAStartThatHasNotReadAnythingMarksNothing(t *testing.T) {
	h := newHarness(t)

	repainter := h.repainter()

	if moved := repainter.scanOnce(); len(moved) != 0 {
		t.Fatalf("a fleet nobody has read marked %v", moved)
	}
}

// TestAPrinterDroppingIntoBusyRepaintsTheBoardWithinOneTick is the tick the operator
// asked for: no job changed, nothing but the state word did, and a board that waited
// two scans to say so would have been read as "printing" in between.
func TestAPrinterDroppingIntoBusyRepaintsTheBoardWithinOneTick(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := fleet(context.Background(), h.chat); err != nil {
		t.Fatalf("open the fleet: %v", err)
	}

	repainter := h.repainter()

	// The first comparison is a baseline: it is the state the board was opened in,
	// and it is what the next one is compared against.
	repainter.scanOnce()

	h.clock.advance(RepaintInterval)

	// The print came off the bed and the machine is busy with the next job's filament
	// change: BUSY, and not one /job path in the tree.
	h.farm.snapshots[0] = midChange()

	moved := repainter.scanOnce()
	if len(moved) != 1 || moved[0] != "abc" {
		t.Fatalf("a state word that changed marked %v, want the printer", moved)
	}

	// One tick is the scan, the mark it earns and the paint: the paint is what a
	// person sees, and it must not need a second scan to happen.
	repainter.Mark(moved...)

	if painted := repainter.paintDue(h.clock.now()); painted != 1 {
		t.Fatalf("one tick painted %d chats, want 1", painted)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Hermes MK4 — BUSY") {
		t.Fatalf("the board reads %q after the machine dropped into BUSY", text)
	}

	if strings.Contains(text, "printing 47%") {
		t.Fatalf("the board still draws the print that has ended: %q", text)
	}
}

// TestAReadingThatChangesNoRowIsNotWrittenDown is the cost rule behind the memory: a
// scan runs every ten seconds and a store write is the whole document, so a reading
// that leaves every row as it was must write nothing at all.
func TestAReadingThatChangesNoRowIsNotWrittenDown(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	repainter := h.repainter()

	repainter.scanOnce()

	row, known := h.store.Doc().MemoryFor("abc")
	if !known || row.File != "milk-crate" || row.Progress == nil || *row.Progress != 47 {
		t.Fatalf("the first scan remembered %+v", row)
	}

	// The same reading again, well inside the minute a row is refreshed at.
	h.clock.advance(2 * time.Second)

	before := fileOf(t, h.store.Path())
	repainter.scanOnce()

	if after := fileOf(t, h.store.Path()); after != before {
		t.Fatal("a scan that changed no row rewrote the document")
	}

	// A progress that moved is a change, and it is written even though the line for a
	// printing printer is made of the live reading rather than the memory: the row is
	// what the line says once the print is over.
	h.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 62, Known: true}
	repainter.scanOnce()

	row, _ = h.store.Doc().MemoryFor("abc")
	if row.Progress == nil || *row.Progress != 62 {
		t.Fatalf("a progress that moved was remembered as %+v", row)
	}
}

// fileOf is the document's bytes, which is how the test above asks whether a scan
// wrote anything at all.
func fileOf(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	return string(raw)
}

// TestAChatThisBotDoesNotSpeakInIsNotRepainted is the other half of the removal
// finding: a screen left behind in a chat that is no longer an audience must stop
// being rewritten. Before this, a removed person's board kept updating live.
//
// The screen has to exist for the test to mean anything, so the card is painted first
// and only the binding is dropped — which is exactly what happens when a person an
// admin had let in is removed and their private chat stops being an audience.
func TestAChatThisBotDoesNotSpeakInIsNotRepainted(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	if _, known := h.store.Doc().ViewFor(h.chat.ChatID, "abc"); !known {
		t.Fatalf("the card left no screen behind, so there is nothing to guard")
	}

	before := h.editsIn(h.chat.ChatID)

	repainter := h.repainter()

	if err := h.store.Update(func(doc *store.Document) error {
		if _, bound := doc.ChatByID(h.chat.ChatID); bound {
			return doc.RemoveChat(h.chat.ChatID)
		}

		return nil
	}); err != nil {
		t.Fatalf("drop the binding: %v", err)
	}

	repainter.Mark("abc")

	if painted := repainter.paintDue(h.clock.now()); painted != 0 {
		t.Fatalf("%d chats were repainted for a chat this bot does not speak in", painted)
	}

	if after := h.editsIn(h.chat.ChatID); after != before {
		t.Fatalf("the screen of a chat this bot does not speak in was rewritten: %d edits before, %d after", before, after)
	}
}
