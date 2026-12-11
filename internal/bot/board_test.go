package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// savedView gives a chat a board message that already exists, which is the state
// every repaint runs in after the first one.
func savedView(t *testing.T, h *harness, chatID int64, device string, messageID int64) {
	t.Helper()

	if err := h.store.Update(func(doc *store.Document) error {
		doc.SetView(store.View{ChatID: chatID, MessageID: messageID, Screen: store.ScreenFleet, Device: device})

		return nil
	}); err != nil {
		t.Fatalf("save a view: %v", err)
	}
}

// TestATimedOutEditPostsNothing is the defect a live install found. Telegram timed
// out for two minutes, every edit failed, and the board answered each failure by
// posting a fresh copy — three card messages for one print, none of them news.
func TestATimedOutEditPostsNothing(t *testing.T) {
	h := newHarness(t)
	savedView(t, h, 105, "", 41)

	h.sender.editFail = context.DeadlineExceeded

	err := h.chat.Board.Paint(105, "", Static(Page{Text: "Hermes MK4 — printing", Keys: nil}))
	if err == nil {
		t.Fatalf("a timed-out edit was reported as a success")
	}

	if len(h.sender.sent) != 0 {
		t.Fatalf("%d messages were posted because an edit timed out", len(h.sender.sent))
	}

	view, known := h.chat.Board.View(105, "")
	if !known || view.MessageID != 41 {
		t.Fatalf("the board forgot which message it owns: %+v", view)
	}
}

// TestADeletedBoardIsReplaced: the one failure that does justify a new message.
func TestADeletedBoardIsReplaced(t *testing.T) {
	h := newHarness(t)
	savedView(t, h, 105, "", 41)

	h.sender.editFail = &telegram.APIError{
		Method:      "editMessageText",
		Code:        400,
		Description: "Bad Request: message to edit not found",
	}

	if err := h.chat.Board.Paint(105, "", Static(Page{Text: "Hermes MK4 — printing"})); err != nil {
		t.Fatalf("a deleted board was not replaced: %v", err)
	}

	if len(h.sender.sent) != 1 {
		t.Fatalf("%d messages were posted, want exactly 1", len(h.sender.sent))
	}

	view, _ := h.chat.Board.View(105, "")
	if view.MessageID == 41 {
		t.Fatalf("the board still points at the message that no longer exists")
	}
}

// TestARefusedEditStillReplaces: a 429 or a 500 is transient and must not post.
func TestARefusedEditStillReplaces(t *testing.T) {
	h := newHarness(t)
	savedView(t, h, 105, "", 41)

	h.sender.editFail = &telegram.APIError{
		Method:      "editMessageText",
		Code:        429,
		Description: "Too Many Requests: retry after 5",
		RetryAfter:  5,
	}

	if err := h.chat.Board.Paint(105, "", Static(Page{Text: "Hermes MK4 — printing"})); err == nil {
		t.Fatalf("a rate-limited edit was reported as a success")
	}

	if len(h.sender.sent) != 0 {
		t.Fatalf("%d messages were posted because Telegram rate-limited an edit", len(h.sender.sent))
	}
}

// TestAnUnchangedBoardStaysOneMessage holds the skip that keeps a repaint loop from
// spending the chat's edit a second on bytes nobody can see change.
func TestAnUnchangedBoardStaysOneMessage(t *testing.T) {
	h := newHarness(t)
	savedView(t, h, 105, "", 41)

	page := Static(Page{Text: "Hermes MK4 — printing"})

	if err := h.chat.Board.Paint(105, "", page); err != nil {
		t.Fatalf("paint: %v", err)
	}

	before := len(h.sender.edits)

	if err := h.chat.Board.Paint(105, "", page); err != nil {
		t.Fatalf("paint again: %v", err)
	}

	if len(h.sender.edits) != before {
		t.Fatalf("an unchanged board was edited again: %d edits before, %d after", before, len(h.sender.edits))
	}

	if len(h.sender.sent) != 0 {
		t.Fatalf("%d new messages were posted for an unchanged board", len(h.sender.sent))
	}
}

var _ = errors.Is

// storedLines is a Lines that answers with one row, whatever it is asked.
type storedLines struct{ text string }

func (s storedLines) Pending(int64, string, time.Time) []store.Outbox {
	return []store.Outbox{{ID: "row-1", Text: s.text}}
}

func (s storedLines) Done([]string) error { return nil }

// TestAPrivateChatsCardDoesNotRepeatTheNewsItWasSent is the operator's paste: one dialog, and the same
// sentence twice — once as the message that arrived and once drawn above the card. A chat that is sent
// its news as messages carries none of it above the card; a group, which is sent none, carries it all.
func TestAPrivateChatsCardDoesNotRepeatTheNewsItWasSent(t *testing.T) {
	page := Page{Screen: store.ScreenCard, Device: "abc", Text: "Hermes MK4 — attention"}

	board := NewBoard(nil, nil, nil, nil)
	board.WithLines(storedLines{text: "⚠ Hermes MK4 needs you · the filament doesn't match (13805)"})

	board.NewsAsMessage = func(int64) bool { return true }

	text, _, _ := board.composed(42, "abc", page)
	if strings.Contains(text, "needs you") {
		t.Fatalf("a private chat's card repeats the news it was sent as a message: %q", text)
	}

	board.NewsAsMessage = func(int64) bool { return false }

	text, _, _ = board.composed(-100, "abc", page)
	if !strings.Contains(text, "needs you") {
		t.Fatalf("a group's card lost the news that only a line can carry: %q", text)
	}
}
