package bot

import (
	"context"
	"errors"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// TestAnOldScreenThatCannotBeDeletedLosesItsButtons is the first half of what the
// marketplace reviewer asked for after approving 0.2.5.
//
// Telegram refuses to delete a message older than 48 hours, so a screen replaced after
// two days stays in the chat. Leaving its buttons working would leave a second control in
// a chat that is meant to hold one, answering into a screen the chat no longer holds.
func TestAnOldScreenThatCannotBeDeletedLosesItsButtons(t *testing.T) {
	h := newHarness(t)

	board := h.chat.Board
	const chat = int64(102)

	fleet := func(context.Context) (Page, error) {
		return Page{Screen: store.ScreenFleet, Text: "the fleet"}, nil
	}

	menu := func(context.Context) (Page, error) {
		return Page{Screen: store.ScreenMenu, Text: "the menu"}, nil
	}

	if err := board.PaintFresh(chat, fleet); err != nil {
		t.Fatalf("the first screen: %v", err)
	}

	held := h.sender.posted[0]

	h.sender.deleteFail = errors.New("Bad Request: message can't be deleted for everyone")

	if err := board.PaintFresh(chat, menu); err != nil {
		t.Fatalf("the second screen: %v", err)
	}

	if len(h.sender.deleted) != 0 {
		t.Fatalf("a screen was deleted although Telegram refused the first one: %v", h.sender.deleted)
	}

	if len(h.sender.cleared) != 1 || h.sender.cleared[0] != held {
		t.Fatalf("the buttons of the screen left behind were not removed: cleared %v, wanted [%d]", h.sender.cleared, held)
	}
}

// TestTheOldScreenGoesOnlyAfterTheNewIdIsSaved is the second half.
//
// The delete is the one act that cannot be taken back. If it ran before the store held
// the new message id, a restart would repaint the id it still had — one that no longer
// exists — and the chat would answer into nothing.
func TestTheOldScreenGoesOnlyAfterTheNewIdIsSaved(t *testing.T) {
	h := newHarness(t)

	board := h.chat.Board
	const chat = int64(102)

	fleet := func(context.Context) (Page, error) {
		return Page{Screen: store.ScreenFleet, Text: "the fleet"}, nil
	}

	menu := func(context.Context) (Page, error) {
		return Page{Screen: store.ScreenMenu, Text: "the menu"}, nil
	}

	if err := board.PaintFresh(chat, fleet); err != nil {
		t.Fatalf("the first screen: %v", err)
	}

	held := h.sender.posted[0]

	var atDelete store.View

	h.sender.deleteHook = func() {
		atDelete, _ = h.store.Doc().ViewFor(chat)
	}

	if err := board.PaintFresh(chat, menu); err != nil {
		t.Fatalf("the second screen: %v", err)
	}

	if len(h.sender.deleted) != 1 || h.sender.deleted[0] != held {
		t.Fatalf("the replaced screen was not deleted: %v", h.sender.deleted)
	}

	if atDelete.MessageID == 0 || atDelete.MessageID == held {
		t.Fatalf("the old screen was deleted while the chat's saved screen was %+v", atDelete)
	}
}
