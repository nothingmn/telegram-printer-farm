package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// unanswered is the Telegram client as the door needs it here: one chat it cannot answer,
// which is what a bot that a person has never messaged gets back, and every other
// call passed to the recording sender.
type unanswered struct {
	inner *sender
	chat  int64
}

func (m *unanswered) SendMessage(ctx context.Context, params telegram.SendMessageParams) (telegram.Message, error) {
	if params.ChatID == m.chat {
		return telegram.Message{}, errors.New("Forbidden: bot can't initiate conversation with a user")
	}

	return m.inner.SendMessage(ctx, params)
}

func (m *unanswered) EditMessageText(ctx context.Context, params telegram.EditMessageTextParams) (telegram.Message, error) {
	return m.inner.EditMessageText(ctx, params)
}

func (m *unanswered) DeleteMessage(ctx context.Context, chatID, messageID int64) error {
	return m.inner.DeleteMessage(ctx, chatID, messageID)
}

func (m *unanswered) ClearButtons(ctx context.Context, chatID, messageID int64) error {
	return m.inner.ClearButtons(ctx, chatID, messageID)
}

func (m *unanswered) AnswerCallbackQuery(ctx context.Context, params telegram.AnswerCallbackQueryParams) error {
	return m.inner.AnswerCallbackQuery(ctx, params)
}

func (m *unanswered) PinMessage(ctx context.Context, chatID, messageID int64) error {
	return m.inner.PinMessage(ctx, chatID, messageID)
}

// TestTheDoorDoesNotNameTheAdminToTheRequester is the review's finding: the line
// that says an administrator cannot be reached lands in the chat of somebody who is
// not admitted, so it names no administrator — not a name, not a handle, not an id.
// Which one it was is in the log, which the operator reads.
func TestTheDoorDoesNotNameTheAdminToTheRequester(t *testing.T) {
	h := newHarness(t)

	admins := []store.Person{{ID: 2, Name: "Dana", Username: "dana", Role: store.RoleAdmin}}

	door := NewDoor(h.store, h.chat.Queue, &unanswered{inner: h.sender, chat: 2},
		func() []store.Person { return admins }, nil, "Garage farm", h.logs.logf)

	if said := door.Ask(telegram.User{ID: 9, FirstName: "Robin", Username: "robin"},
		telegram.Chat{ID: 109, Type: "private"}); said == "" {
		t.Fatal("the door told the requester nothing")
	}

	line := ""

	for _, text := range h.sender.textsTo(109) {
		if strings.Contains(text, "cannot reach an administrator") {
			line = text
		}
	}

	if line == "" {
		t.Fatalf("the requester reads %v", h.sender.textsTo(109))
	}

	if !strings.Contains(line, "an administrator has to send me any message in a private chat once") {
		t.Fatalf("the line does not say what has to happen: %q", line)
	}

	// The requester's own name and id are theirs; anything about who runs the farm
	// is not.
	for _, forbidden := range []string{"Dana", "dana", "admin 2", "admin (2)"} {
		if strings.Contains(line, forbidden) {
			t.Fatalf("the requester was told %q: %q", forbidden, line)
		}
	}

	if len(h.sender.textsTo(2)) != 0 {
		t.Fatalf("the admin's chat was reached after all: %v", h.sender.textsTo(2))
	}

	// And the operator can still find out which admin could not be reached.
	if h.logs.count("could not be sent to admin 2") == 0 {
		t.Fatalf("the log does not name the admin: %v", h.logs.all())
	}
}

// TestTheDenyButtonCarriesTheVerbThatDenies is Prusa's finding: both Deny keys sent "dn", which is now
// the dialog's Cancel, so pressing Deny did nothing at all.
func TestTheDenyButtonCarriesTheVerbThatDenies(t *testing.T) {
	keys := requestButtons(4242)

	if len(keys.InlineKeyboard) != 1 || len(keys.InlineKeyboard[0]) != 2 {
		t.Fatalf("the request carries %+v", keys.InlineKeyboard)
	}

	if got := keys.InlineKeyboard[0][1].CallbackData; got != "ny:4242" {
		t.Fatalf("the Deny key carries %q, and the router answers that verb with %q", got, cbDeny)
	}

	if got := keys.InlineKeyboard[0][0].CallbackData; got != "lt:4242" {
		t.Fatalf("the Let in key carries %q", got)
	}
}
