package bot

import (
	"context"
	"strings"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// TestEveryCommandEditsTheConsole is the operator's request, in one function: a chat
// has one console, every command is an edit of it, and nothing is posted after the
// first screen.
//
// It replaces the rule this file used to hold, which was that a command posted a new
// message and took the previous one out of the chat. That kept the chat to one screen
// and still made it grow: six commands a day is six deletions and six messages, and the
// operator's own words were that he was tired of clearing the chat to find the current
// state.
func TestEveryCommandEditsTheConsole(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.allow(t, 2, store.RoleAdmin)

	if err := fleet(context.Background(), h.chat); err != nil {
		t.Fatalf("fleet: %v", err)
	}

	first := h.messageFor(t, h.chat.ChatID, "")

	if sends := h.sendsIn(h.chat.ChatID); sends != 1 {
		t.Fatalf("%d messages were posted for the first screen, want 1", sends)
	}

	commands := []struct {
		name string
		run  func() error
	}{
		{"/jobs", func() error { return jobs(context.Background(), h.chat) }},
		{"/alerts", func() error { return alerts(context.Background(), h.chat) }},
		{"/people", func() error { return people(context.Background(), h.chat) }},
		{"/help", func() error { return help(context.Background(), h.chat) }},
		{"/start", func() error { return start(context.Background(), h.chat) }},
	}

	for _, command := range commands {
		if err := command.run(); err != nil {
			t.Fatalf("%s: %v", command.name, err)
		}

		if sends := h.sendsIn(h.chat.ChatID); sends != 1 {
			t.Fatalf("%s posted a second message: %d in this chat", command.name, sends)
		}

		if id := h.messageFor(t, h.chat.ChatID, ""); id != first {
			t.Fatalf("%s moved the console to message %d, and it was %d", command.name, id, first)
		}
	}

	if edits := h.editsTo(first); edits != len(commands) {
		t.Fatalf("the console had %d edits for %d commands, want one each", edits, len(commands))
	}

	if len(h.sender.deleted) != 0 {
		t.Fatalf("a message was deleted, and nothing is deleted any more: %v", h.sender.deleted)
	}
}

// TestAConsoleThatWasNeverPostedIsPostedOnce is the first screen of a fresh chat: there
// is no message to edit, so one is posted and remembered, and the one after it is an
// edit.
func TestAConsoleThatWasNeverPostedIsPostedOnce(t *testing.T) {
	h := newHarness(t)

	if _, known := h.store.Doc().ViewFor(h.chat.ChatID, ""); known {
		t.Fatal("the harness chat already holds a console")
	}

	if err := help(context.Background(), h.chat); err != nil {
		t.Fatalf("help: %v", err)
	}

	id := h.messageFor(t, h.chat.ChatID, "")

	if sends := h.sendsIn(h.chat.ChatID); sends != 1 {
		t.Fatalf("%d messages were posted for a chat with no console, want 1", sends)
	}

	if len(h.sender.pinned) != 0 {
		t.Fatalf("the console was pinned, and only a printer's card is pinned: %v", h.sender.pinned)
	}

	if err := fleet(context.Background(), h.chat); err != nil {
		t.Fatalf("fleet: %v", err)
	}

	if sends := h.sendsIn(h.chat.ChatID); sends != 1 {
		t.Fatalf("the second command posted a message: %d in this chat", sends)
	}

	if edits := h.editsTo(id); edits != 1 {
		t.Fatalf("the second command made %d edits to the console, want 1", edits)
	}
}

// TestAPressOnTheFleetOpensThePrintersOwnMessage is what a printer button does now that
// a printer's card lives in its own message: the card is drawn there, the console keeps
// the fleet it was showing, and nothing is posted for a printer the chat already has.
func TestAPressOnTheFleetOpensThePrintersOwnMessage(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := fleet(context.Background(), h.chat); err != nil {
		t.Fatalf("fleet: %v", err)
	}

	console := h.messageFor(t, h.chat.ChatID, "")
	consoleEdits := h.editsTo(console)

	// The press arrives on the console, exactly as pressing a printer's name does.
	h.chat.MessageID = console

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	cardMessage := h.messageFor(t, h.chat.ChatID, "abc")

	if cardMessage == console {
		t.Fatal("the card was drawn in the console, and a printer's card is its own message")
	}

	text, _ := h.drawnIn(t, cardMessage)

	if !strings.Contains(text, "Hermes MK4 — printing") {
		t.Fatalf("the printer's message reads %q", text)
	}

	if edits := h.editsTo(console); edits != consoleEdits {
		t.Fatalf("pressing a printer's name rewrote the console %d times", edits-consoleEdits)
	}

	if len(h.sender.pinned) != 1 || h.sender.pinned[0] != cardMessage {
		t.Fatalf("the printer's message was pinned as %v, want [%d]", h.sender.pinned, cardMessage)
	}
}

// TestAPrintersMessageIsOnePerPrinter is the other half: two printers in one chat are
// two messages, each pinned once, and neither is posted twice.
func TestAPrintersMessageIsOnePerPrinter(t *testing.T) {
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

	if first == second {
		t.Fatal("both printers were drawn in one message")
	}

	if sends := h.sendsIn(h.chat.ChatID); sends != 2 {
		t.Fatalf("%d messages were posted for two printers, want 2", sends)
	}

	if len(h.sender.pinned) != 2 {
		t.Fatalf("the pins were %v, want one per printer", h.sender.pinned)
	}

	// A second visit to a printer posts its card again, and takes the one it replaces
	// out of the chat. That is what makes a cleared chat recoverable: Telegram sends a
	// bot no event when somebody clears their history, so asking for the card has to be
	// enough, and an edit into a message they cannot see would look like a dead module.
	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the first card again: %v", err)
	}

	if sends := h.sendsIn(h.chat.ChatID); sends != 3 {
		t.Fatalf("reopening a printer posts a fresh card: %d messages in this chat, want 3", sends)
	}

	if len(h.sender.deleted) != 1 {
		t.Fatalf("the card it replaced was not removed: %v", h.sender.deleted)
	}
}

// TestARefusedPinDoesNotBreakTheCard is the tolerance the operator asked for: a chat
// where the bot may not manage pinned messages still gets its cards.
func TestARefusedPinDoesNotBreakTheCard(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	h.sender.pinFail = &telegram.APIError{
		Method:      "pinChatMessage",
		Code:        400,
		Description: "Bad Request: not enough rights to manage pinned messages in the chat",
	}

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("a refused pin broke the paint: %v", err)
	}

	if h.messageFor(t, h.chat.ChatID, "abc") == 0 {
		t.Fatal("the printer's message was not remembered")
	}

	if h.logs.count("could not be pinned") != 1 {
		t.Fatalf("the refusal was logged %d times, want once: %v", h.logs.count("could not be pinned"), h.logs.all())
	}
}

// TestThePinnedMessageIsThePrintersOwn keeps the operator's arrangement: the cards are
// at the top of the chat, and the console — where commands are answered — is not.
func TestThePinnedMessageIsThePrintersOwn(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := fleet(context.Background(), h.chat); err != nil {
		t.Fatalf("fleet: %v", err)
	}

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	console := h.messageFor(t, h.chat.ChatID, "")

	for _, pinned := range h.sender.pinned {
		if pinned == console {
			t.Fatal("the console was pinned")
		}
	}

	if len(h.sender.pinned) != 1 {
		t.Fatalf("the pins were %v, want the card alone", h.sender.pinned)
	}
}
