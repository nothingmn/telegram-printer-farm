package bot

import (
	"context"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Board is the one message each chat holds.
//
// Every screen is an edit of it: /fleet, a printer's card, the stop
// confirmation, the people list. Nothing accumulates in the chat, the history
// stays a log of what was announced, and "back" is a button rather than a scroll.
//
// The message id lives in the module's own store, keyed by chat, so a restart
// repaints the same message instead of posting a second one for ever. An instance
// the operator granted no directory cannot remember an id: it runs, and every
// screen is a new message, which is worse and said out loud in the README.
type Board struct {
	store  *store.Store
	queue  Queue
	client Sender
	now    func() time.Time
	logf   func(format string, args ...any)
}

// NewBoard builds a board over a store which may be nil.
func NewBoard(st *store.Store, queue Queue, client Sender, logf func(format string, args ...any)) *Board {
	if logf == nil {
		logf = func(string, ...any) {}
	}

	return &Board{store: st, queue: queue, client: client, now: time.Now, logf: logf}
}

// View answers the message id and screen a chat holds.
func (b *Board) View(chatID int64) (store.View, bool) {
	if b.store == nil {
		return store.View{}, false
	}

	return b.store.Doc().ViewFor(chatID)
}

// Paint redraws a chat's one message, in place.
//
// The builder runs on the send queue's goroutine, before the edit, so a screen
// that needs a read makes it there rather than on the poll goroutine. An edit that
// Telegram refuses because nothing changed is a success: this module paints the
// same screen repeatedly and a repaint is not a failure. Any other refusal is a
// message the person deleted or one this bot may not edit, and the answer to both
// is a fresh board rather than nothing.
func (b *Board) Paint(chatID int64, build Builder) error {
	return b.queue.Enqueue(chatID, func(ctx context.Context) (telegram.Message, error) {
		page, err := build(ctx)
		if err != nil {
			b.logf("the screen for chat %d could not be built: %v", chatID, err)

			return telegram.Message{}, err
		}

		held, known := b.View(chatID)

		if known && held.MessageID != 0 {
			edited, err := b.client.EditMessageText(ctx, telegram.EditMessageTextParams{
				ChatID:      chatID,
				MessageID:   held.MessageID,
				Text:        page.Text,
				ReplyMarkup: page.Keys,
			})
			if err == nil {
				b.remember(chatID, edited.MessageID, page)

				return edited, nil
			}

			if telegram.IsNotModified(err) {
				b.remember(chatID, held.MessageID, page)

				return telegram.Message{MessageID: held.MessageID, Chat: telegram.Chat{ID: chatID}}, nil
			}

			b.logf("the board in chat %d could not be edited, so a new one is posted: %v", chatID, err)
		}

		sent, err := b.client.SendMessage(ctx, telegram.SendMessageParams{
			ChatID:      chatID,
			Text:        page.Text,
			ReplyMarkup: page.Keys,
		})
		if err != nil {
			return sent, err
		}

		if sent.MessageID != 0 {
			b.remember(chatID, sent.MessageID, page)
		}

		return sent, nil
	})
}

// remember records which message this chat's board lives in, and what it draws.
//
// A failed write is logged rather than answered: the message is already on the
// screen, and the cost of a lost id is one stale board above the next one, not a
// person seeing nothing.
func (b *Board) remember(chatID, messageID int64, page Page) {
	if b.store == nil || messageID == 0 {
		return
	}

	err := b.store.Update(func(doc *store.Document) error {
		doc.SetView(store.View{
			ChatID:    chatID,
			MessageID: messageID,
			Screen:    page.Screen,
			Device:    page.Device,
			Person:    page.Person,
			EditedAt:  b.now().UTC(),
		})

		return nil
	})
	if err != nil {
		b.logf("the board's message id for chat %d was not saved: %v", chatID, err)
	}
}
