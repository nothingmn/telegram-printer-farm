package bot

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// TestAMuteFromTheAlertsScreenTakesEffectAndSurvivesARestart is the per-printer control
// the operator asked for: the button on the alerts screen mutes that printer in this
// chat, the row says so and offers the way back, and the mute is in the module's own
// store rather than in the screen's memory — so a restart still knows it.
func TestAMuteFromTheAlertsScreenTakesEffectAndSurvivesARestart(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "ATTENTION")

	h.farm.snapshots[0].Issues = []printer.Issue{{
		Reason: reasonAwaitingOperator, Severity: "error", Detail: "Filament runout detected",
	}}

	if err := alerts(context.Background(), h.chat); err != nil {
		t.Fatalf("open the alerts screen: %v", err)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	if !contains(labels(keys), "Mute Hermes MK4") {
		t.Fatalf("the alerts screen offers %v", labels(keys))
	}

	if !strings.Contains(text, "Needs you:") {
		t.Fatalf("the alerts screen reads %q", text)
	}

	if err := toggleMute(h.chat, Code("abc")); err != nil {
		t.Fatalf("mute from the alerts screen: %v", err)
	}

	text, keys = h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "muted in this chat") {
		t.Fatalf("the muted row reads %q", text)
	}

	if !contains(labels(keys), "Unmute Hermes MK4") {
		t.Fatalf("the muted screen offers %v", labels(keys))
	}

	// A second process over the same directory: the mute was written to the store, not
	// kept in the screen.
	restarted, err := store.Open(filepath.Dir(h.store.Path()))
	if err != nil {
		t.Fatalf("reopen the store: %v", err)
	}

	if !restarted.Doc().Muted(h.chat.ChatID, "abc") {
		t.Fatal("the mute did not survive a restart")
	}

	// And the same button takes it back.
	if err := toggleMute(h.chat, Code("abc")); err != nil {
		t.Fatalf("unmute from the alerts screen: %v", err)
	}

	if h.store.Doc().Muted(h.chat.ChatID, "abc") {
		t.Fatal("the printer is still muted after the unmute")
	}

	if text, _ := h.shownIn(t, h.chat.ChatID); strings.Contains(text, "muted in this chat") {
		t.Fatalf("the unmuted row reads %q", text)
	}
}

// TestAnAlertsScreenKeepsItselfCurrent is the repaint lane: a dialog appearing on a
// printer, and a printer whose session ends, both mark the chat whose screen is
// /alerts — so a screen somebody is reading stops saying "nothing needs you".
func TestAnAlertsScreenKeepsItselfCurrent(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := alerts(context.Background(), h.chat); err != nil {
		t.Fatalf("open the alerts screen: %v", err)
	}

	if held, _ := h.shownIn(t, h.chat.ChatID); !strings.Contains(held, "nothing needs you") {
		t.Fatalf("the alerts screen reads %q", held)
	}

	repainter := h.repainter()

	// A dialog goes up on the machine: the durable lane marks that printer.
	h.farm.snapshots[0].Issues = []printer.Issue{{
		Reason: reasonAwaitingOperator, Severity: "error", Detail: "Filament runout detected",
	}}

	repainter.Mark("abc")
	h.clock.advance(time.Second)

	if painted := repainter.paintDue(h.clock.now()); painted != 1 {
		t.Fatalf("a printer that needs a person painted %d chats, want 1", painted)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Needs you:") || !strings.Contains(text, "Filament runout detected") {
		t.Fatalf("the repainted alerts screen reads %q", text)
	}

	// The session ends: the record says so, and the same screen moves the printer to the
	// other group.
	h.farm.snapshots[0].Issues = nil
	h.farm.snapshots[0].Connected = false
	h.farm.snapshots[0].Job.Live = false

	repainter.Mark("abc")
	h.clock.advance(time.Second)

	if painted := repainter.paintDue(h.clock.now()); painted != 1 {
		t.Fatalf("a printer that stopped reporting painted %d chats, want 1", painted)
	}

	text, _ = h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Not reporting:") || !strings.Contains(text, "Hermes MK4 — disconnected") {
		t.Fatalf("the repainted alerts screen reads %q", text)
	}

	if len(h.sender.posted) != 1 {
		t.Fatalf("the repaints posted a second message: %d in this chat", len(h.sender.posted))
	}
}
