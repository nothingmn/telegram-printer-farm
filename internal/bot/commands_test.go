package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// wedged is the snapshot the operator's own printer looked like after a stop was
// taken during a filament change: the machine saying PRINTING, a job at nought
// percent with eighty-nine seconds printed, the nozzle cooling to a target of zero,
// and nothing in the tree moving for minutes. Every field here was measured.
func wedged() printer.Snapshot {
	return printer.Snapshot{
		ID:        "abc",
		Name:      "Hermes MK4",
		Connected: true,
		State:     printer.Reading[string]{Value: printer.StatePrinting, Known: true},
		Job: printer.Job{
			Live:     true,
			Running:  printer.Reading[bool]{Value: true, Known: true},
			Progress: printer.Reading[float64]{Value: 0, Known: true},
			Printing: printer.Reading[time.Duration]{Value: 89 * time.Second, Known: true},
			Display:  printer.Reading[string]{Value: "milk-crate", Known: true},
		},
		Nozzle: printer.Temperature{
			Now:    printer.Reading[float64]{Value: 40, Known: true},
			Target: printer.Reading[float64]{Value: 0, Known: true},
		},
		Bed:        printer.Temperature{Now: printer.Reading[float64]{Value: 23, Known: true}},
		LastChange: time.Now(),
	}
}

// cardOffersReset draws the card at this harness's current moment and answers whether
// the row carries the Reset key.
func cardOffersReset(t *testing.T, h *harness) bool {
	t.Helper()

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	_, keys := h.shownIn(t, h.chat.ChatID)

	return contains(labels(keys), "Reset")
}

// TestAVerbWaitsPastASecondForThePrinterToMoveAndStopsAsSoonAsItDoes is the longer
// wait the operator's printer earned: the machine that sat on PRINTING for minutes
// after a stop arrived a second and a half late, and the old wait of under a second
// had already given up on it.
func TestAVerbWaitsPastASecondForThePrinterToMoveAndStopsAsSoonAsItDoes(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	// The record is read once before the loop, and the printer catches up on the
	// fourth read: a second and a half after the verb arrived.
	h.acknowledges("abc", 3, "PAUSED", resumeCaps...)

	started := time.Now()

	after, confirmed := h.chat.awaitState(context.Background(), "abc", printer.StatePrinting)

	waited := time.Since(started)

	if !confirmed || stateOf(after) != printer.StatePaused {
		t.Fatalf("the wait answered %q after %s, want the state the printer reached", stateOf(after), waited)
	}

	if waited <= time.Second {
		t.Fatalf("the wait gave up after %s, and one second is what it used to be", waited)
	}

	// It settles on the read that moved: a fourth read would be the wait carrying on
	// after the answer had arrived.
	if reads := h.farm.readsOf("abc"); reads != 4 {
		t.Fatalf("the record was read %d times for a printer that moved on the fourth, want 4", reads)
	}

	if waited > 4*time.Second {
		t.Fatalf("the wait took %s for a printer that moved at a second and a half", waited)
	}
}

// TestAnOutstandingCommandIsDrawnOnTheCardUntilTheWordMoves is the other half of the
// operator's defect: a command the printer has not acted on has to stay visible on
// the card, so a person watching it knows something is still waiting rather than that
// their press did nothing.
func TestAnOutstandingCommandIsDrawnOnTheCardUntilTheWordMoves(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	h.chat.Outstanding.Note("abc", VerbStop, printer.StatePrinting, h.now)

	repainter := h.repainter()
	h.clock.advance(RepaintInterval)

	// A card that is open while the machine sits still: three repaints, each one
	// drawn from the same reading as the one before.
	for repaint := 0; repaint < 3; repaint++ {
		repainter.Mark("abc")

		if painted := repainter.paintDue(h.clock.now()); painted != 1 {
			t.Fatalf("repaint %d painted %d chats, want 1", repaint, painted)
		}

		text, _ := h.shownIn(t, h.chat.ChatID)

		if !strings.Contains(text, "waiting for Hermes MK4 to stop…") {
			t.Fatalf("repaint %d lost the wait:\\n%s", repaint, text)
		}

		h.clock.advance(RepaintInterval)
	}

	// The printer's own word moves, which is the wait's end whatever it moved to.
	h.farm.snapshots[0] = snapshotOf("abc", printer.StateIdle, true)
	h.farm.records["abc"] = deviceRecord("abc", printer.StateIdle, pauseCaps...)

	repainter.Mark("abc")

	if painted := repainter.paintDue(h.clock.now()); painted != 1 {
		t.Fatalf("the repaint after the word moved painted %d chats, want 1", painted)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if strings.Contains(text, "waiting for") {
		t.Fatalf("the card still waits after the printer moved:\\n%s", text)
	}
}

// TestAWaitOlderThanFiveMinutesIsNotDrawn is the ceiling on that memory: a card is
// not allowed to carry yesterday's wait for ever, and the line is gone from the card
// and not only from the store.
func TestAWaitOlderThanFiveMinutesIsNotDrawn(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	snapshot := h.farm.snapshots[0]
	h.chat.Outstanding.Note("abc", VerbStop, printer.StatePrinting, h.now)

	freshAt := h.now.Add(WaitTTL - time.Second)

	fresh := h.chat.Outstanding.Facts(snapshot, freshAt)
	if fresh.Wait == "" {
		t.Fatalf("a wait %.0f seconds old was already gone", WaitTTL.Seconds()-1)
	}

	page := CardPage(snapshot, deviceRecord("abc", printer.StatePrinting), h.chat.Guard, Controls{},
		freshAt, nil, fresh)
	if !strings.Contains(page.Text, "waiting for Hermes MK4 to stop…") {
		t.Fatalf("the card at four minutes reads:\\n%s", page.Text)
	}

	oldAt := h.now.Add(WaitTTL + time.Second)

	old := h.chat.Outstanding.Facts(snapshot, oldAt)
	if old.Wait != "" {
		t.Fatalf("a wait %.0f seconds old is still drawn as %q", WaitTTL.Seconds()+1, old.Wait)
	}

	page = CardPage(snapshot, deviceRecord("abc", printer.StatePrinting), h.chat.Guard, Controls{},
		oldAt, nil, old)
	if strings.Contains(page.Text, "waiting for") {
		t.Fatalf("the card at five minutes and a second reads:\\n%s", page.Text)
	}
}

// TestResetIsOfferedOnlyOnAWedgedPrinter is the whole of the condition: the machine
// saying PRINTING, a job with a progress and a printed time, that printed time standing
// still over a minute, and a nozzle that is not being held hot. Each of these is one
// case below, and every one of them but the first must leave the key off the card.
func TestResetIsOfferedOnlyOnAWedgedPrinter(t *testing.T) {
	t.Run("wedged", func(t *testing.T) {
		h := newHarness(t)
		h.withPrinter("abc", printer.StatePrinting, VerbReset)
		h.farm.snapshots[0] = wedged()

		// The first sight of eighty-nine seconds, and then the same number a minute
		// later: this is the two readings the condition is made of.
		h.chat.Outstanding.Facts(wedged(), h.now)
		h.chat.Now = h.now.Add(WedgeWindow + time.Second)

		if !cardOffersReset(t, h) {
			t.Fatal("a wedged printer has no Reset key")
		}
	})

	t.Run("progress moving", func(t *testing.T) {
		h := newHarness(t)
		h.withPrinter("abc", printer.StatePrinting, VerbReset)
		h.farm.snapshots[0] = wedged()

		h.chat.Outstanding.Facts(wedged(), h.now)

		moving := wedged()
		moving.Job.Printing = printer.Reading[time.Duration]{Value: 149 * time.Second, Known: true}
		moving.Job.Progress = printer.Reading[float64]{Value: 3, Known: true}

		h.farm.snapshots[0] = moving
		h.chat.Now = h.now.Add(WedgeWindow + time.Second)

		if cardOffersReset(t, h) {
			t.Fatal("a printer that is making progress was offered Reset")
		}
	})

	t.Run("paused", func(t *testing.T) {
		h := newHarness(t)
		h.withPrinter("abc", printer.StatePaused, VerbReset)

		paused := wedged()
		paused.State = printer.Reading[string]{Value: printer.StatePaused, Known: true}
		h.farm.snapshots[0] = paused

		h.chat.Outstanding.Facts(paused, h.now)
		h.chat.Now = h.now.Add(WedgeWindow + time.Second)

		if cardOffersReset(t, h) {
			t.Fatal("a paused printer was offered Reset")
		}
	})

	t.Run("one reading", func(t *testing.T) {
		h := newHarness(t)
		h.withPrinter("abc", printer.StatePrinting, VerbReset)
		h.farm.snapshots[0] = wedged()

		// Nothing has been seen twice yet: the first card is the first reading, and one
		// reading is not a standstill.
		if cardOffersReset(t, h) {
			t.Fatal("a printer seen once was offered Reset")
		}
	})

	t.Run("nozzle hot", func(t *testing.T) {
		h := newHarness(t)
		h.withPrinter("abc", printer.StatePrinting, VerbReset)

		hot := wedged()
		hot.Nozzle.Target = printer.Reading[float64]{Value: 215, Known: true}
		h.farm.snapshots[0] = hot

		h.chat.Outstanding.Facts(hot, h.now)
		h.chat.Now = h.now.Add(WedgeWindow + time.Second)

		if cardOffersReset(t, h) {
			t.Fatal("a printer whose nozzle is being held hot was offered Reset")
		}
	})
}

// TestResetSendsTheCommandWithNoArgumentsAndSaysWhatThePrinterReports is the press:
// the confirmation asks first, the verb reaches the printer with nothing attached to
// it, and the card that follows says the printer's own word rather than this module's
// guess.
func TestResetSendsTheCommandWithNoArgumentsAndSaysWhatThePrinterReports(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", printer.StatePrinting, VerbReset)
	h.farm.snapshots[0] = wedged()
	h.farm.jobs["abc"] = jobsWith("job-1")

	h.chat.Outstanding.Facts(wedged(), h.now)
	h.chat.Now = h.now.Add(WedgeWindow + time.Second)

	if err := h.chat.AskReset(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("asking to reset sent %v", sent)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Reset Hermes MK4?") {
		t.Fatalf("the confirmation does not name the printer:\\n%s", text)
	}

	if !strings.Contains(text, "print on the bed is lost") {
		t.Fatalf("the confirmation does not name the cost:\\n%s", text)
	}

	if err := h.chat.ConfirmVerb(pendingNonce(t, h)); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	sent := h.farm.sent()
	if len(sent) != 1 || sent[0] != "abc "+VerbReset {
		t.Fatalf("the printer was sent %v, want one %s", sent, VerbReset)
	}

	if argued := h.farm.withArguments(); len(argued) != 0 {
		t.Fatalf("a reset carried arguments: %+v", argued)
	}

	text, _ = h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Reset sent · the printer still says PRINTING") {
		t.Fatalf("the card does not say what the printer reports:\\n%s", text)
	}

	if !strings.Contains(text, "waiting for Hermes MK4 to reset…") {
		t.Fatalf("the card does not say what it is waiting for:\\n%s", text)
	}
}

// TestAConfirmedResetIsRefusedWhenThePrinterRecovers is the dialog's discipline on
// this verb: the question the confirmation answered was whether the machine was
// wedged, and it is asked again at the press rather than trusted from the card.
func TestAConfirmedResetIsRefusedWhenThePrinterRecovers(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", printer.StatePrinting, VerbReset)
	h.farm.snapshots[0] = wedged()
	h.farm.jobs["abc"] = jobsWith("job-1")

	h.chat.Outstanding.Facts(wedged(), h.now)
	h.chat.Now = h.now.Add(WedgeWindow + time.Second)

	if err := h.chat.AskReset(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	nonce := pendingNonce(t, h)

	// The machine comes back to itself between the card and the press.
	h.farm.snapshots[0] = snapshotOf("abc", printer.StateIdle, true)
	h.farm.records["abc"] = deviceRecord("abc", printer.StateIdle, VerbReset)

	if err := h.chat.ConfirmVerb(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a printer that no longer looks stuck was sent %v", sent)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "question changed on the printer") ||
		!strings.Contains(text, "no longer looks stuck") {
		t.Fatalf("the refusal reads:\\n%s", text)
	}
}

// TestANonAdminCannotResetAPrinter is the admin rule: Reset is drawn for an admin and
// refused for a member at the press, against the list as it stands then.
func TestANonAdminCannotResetAPrinter(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	member := store.Person{ID: 3, Name: "Robin", Role: store.RoleMember}
	if err := f.auth.AddMember(member.ID, member.Name, member.Role, 2); err != nil {
		t.Fatalf("add the member: %v", err)
	}

	f.held.withPrinter("abc", printer.StatePrinting, VerbReset)
	f.held.farm.snapshots[0] = wedged()

	f.runner.pressed(context.Background(), &telegram.CallbackQuery{
		ID:   "press-reset",
		From: telegram.User{ID: 3, FirstName: "Robin"},
		Message: &telegram.Message{
			MessageID: 5,
			Chat:      telegram.Chat{ID: -100, Type: "group", Title: "the garage"},
		},
		Data: "rq:" + Code("abc"),
	})

	answers := f.held.sender.answered()

	if len(answers) != 1 {
		t.Fatalf("%d answers to one press, want 1", len(answers))
	}

	if !strings.Contains(answers[0].Text, "Only an admin") || !answers[0].ShowAlert {
		t.Fatalf("the refusal reads %q (alert %v)", answers[0].Text, answers[0].ShowAlert)
	}

	if sent := f.held.farm.sent(); len(sent) != 0 {
		t.Fatalf("a member's press sent %v", sent)
	}

	if held := f.store.Doc().Confirmations; len(held) != 0 {
		t.Fatalf("a member's press minted %d confirmations", len(held))
	}
}

// TestAPrinterThisModuleMayNotOperateIsNotOfferedAReset is the other refusal: the
// grant is asked about before the key is drawn and again before anything is sent, and
// the card says what an administrator has to do about it.
func TestAPrinterThisModuleMayNotOperateIsNotOfferedAReset(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", printer.StatePrinting, VerbReset)
	h.farm.snapshots[0] = wedged()

	host := h.withControl()
	host.grant(false)

	h.chat.Outstanding.Facts(wedged(), h.now)
	h.chat.Now = h.now.Add(WedgeWindow + time.Second)

	if cardOffersReset(t, h) {
		t.Fatal("a printer this module may not operate was offered Reset")
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "An administrator must grant control on this printer") {
		t.Fatalf("the card does not name the grant:\\n%s", text)
	}

	if err := h.chat.AskReset(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a printer this module may not operate was sent %v", sent)
	}

	if held := h.store.Doc().Confirmations; len(held) != 0 {
		t.Fatalf("a refused reset minted %d confirmations", len(held))
	}
}
