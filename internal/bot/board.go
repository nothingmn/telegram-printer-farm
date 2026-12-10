package bot

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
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

	// shown is the fingerprint of the bytes each chat's one message last drew.
	//
	// It is what makes a repaint free when nothing changed: the board is repainted
	// from a reading that moves every couple of seconds, and an edit that would
	// draw the same text and the same keys is skipped before any call is made
	// rather than sent and refused as "message is not modified". Telegram's limit
	// is about one edit a second per chat, and a board that spent it on identical
	// pictures would have none left for the ones that matter.
	//
	// It is memory, not the store: after a restart the first paint of an open
	// screen is one edit, which either lands or answers "not modified", and both
	// are a success.
	mu    sync.Mutex
	shown map[int64]string
}

// NewBoard builds a board over a store which may be nil.
func NewBoard(st *store.Store, queue Queue, client Sender, logf func(format string, args ...any)) *Board {
	if logf == nil {
		logf = func(string, ...any) {}
	}

	return &Board{
		store:  st,
		queue:  queue,
		client: client,
		now:    time.Now,
		logf:   logf,
		shown:  map[int64]string{},
	}
}

// View answers the message id and screen a chat holds.
func (b *Board) View(chatID int64) (store.View, bool) {
	if b.store == nil {
		return store.View{}, false
	}

	return b.store.Doc().ViewFor(chatID)
}

// Views is every chat's one message, as the store holds them. It is how a
// repaint finds the chats whose screen draws a printer that has just changed.
func (b *Board) Views() []store.View {
	if b.store == nil {
		return nil
	}

	return b.store.Doc().Views
}

// PaintFresh draws a screen as a new message and adopts it as the chat's one screen.
//
// It is what a command is answered with: the screen appears under what the person just
// typed, instead of being edited into a message a week up the history. The message it
// replaces is deleted, so the chat keeps one screen and the announcements around it.
func (b *Board) PaintFresh(chatID int64, build Builder) error {
	return b.queue.EnqueueCoalesced(chatID, "board", func(ctx context.Context) (telegram.Message, error) {
		page, err := build(ctx)
		if err != nil {
			if errors.Is(err, ErrNoPaint) {
				return telegram.Message{}, nil
			}

			b.logf("the screen for chat %d could not be built: %v", chatID, err)

			return telegram.Message{}, err
		}

		held, known := b.View(chatID)

		sent, err := b.client.SendMessage(ctx, telegram.SendMessageParams{
			ChatID:      chatID,
			Text:        page.Text,
			ReplyMarkup: page.Keys,
		})
		if err != nil {
			return sent, err
		}

		// The new id goes on record first, and the old screen is removed only once the
		// store has it. A delete that raced the save would leave a chat whose saved
		// screen is a message that no longer exists.
		saved := sent.MessageID != 0 && b.remember(chatID, sent.MessageID, page) == nil

		if !saved {
			return sent, nil
		}

		if known && held.MessageID != 0 && held.MessageID != sent.MessageID {
			if err := b.client.DeleteMessage(ctx, chatID, held.MessageID); err != nil {
				b.logf("the screen chat %d held before could not be removed: %v", chatID, err)

				// Telegram refuses to delete a message older than 48 hours. The screen
				// stays, so its buttons go: a screen nobody can press is history, and one
				// that still answers is a second control in a chat meant to hold one.
				if err := b.client.ClearButtons(ctx, chatID, held.MessageID); err != nil {
					b.logf("the buttons on the screen chat %d held before could not be removed: %v", chatID, err)
				}
			}
		}

		return sent, nil
	})
}

// same reports whether a chat's message already draws this page, byte for byte.
func (b *Board) same(chatID int64, page Page) bool {
	held := fingerprint(page)

	b.mu.Lock()
	defer b.mu.Unlock()

	shown, known := b.shown[chatID]

	return known && shown == held
}

// fingerprint is what a page would put on the screen: the text and the keys,
// serialised, so a repaint of the same picture compares equal.
func fingerprint(page Page) string {
	keys := ""

	if page.Keys != nil {
		if raw, err := json.Marshal(page.Keys); err == nil {
			keys = string(raw)
		}
	}

	return page.Text + "\x00" + keys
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
	return b.queue.EnqueueCoalesced(chatID, "board", func(ctx context.Context) (telegram.Message, error) {
		page, err := build(ctx)
		if err != nil {
			if errors.Is(err, ErrNoPaint) {
				// A repaint with nothing to draw: the screen is not one this
				// board redraws from a reading, so it is left exactly as it is.
				return telegram.Message{}, nil
			}

			b.logf("the screen for chat %d could not be built: %v", chatID, err)

			return telegram.Message{}, err
		}

		held, known := b.View(chatID)

		if known && held.MessageID != 0 && b.same(chatID, page) {
			// The message already shows these exact bytes. Nothing is sent: an
			// edit here would be refused as "not modified" at best, and would
			// spend this chat's one edit a second at worst.
			return telegram.Message{MessageID: held.MessageID, Chat: telegram.Chat{ID: chatID}}, nil
		}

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

			if !telegram.IsEditImpossible(err) {
				// A timeout, a 429, a server error: the message is still there and the
				// next repaint will try again. Posting a new one here is what turned a
				// two-minute network blip into three stray messages in a farmer's chat,
				// each a stale copy of a card he was already reading.
				return telegram.Message{MessageID: held.MessageID, Chat: telegram.Chat{ID: chatID}}, err
			}

			b.logf("the board in chat %d can no longer be edited, so a new one is posted: %v", chatID, err)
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
			_ = b.remember(chatID, sent.MessageID, page)
		}

		return sent, nil
	})
}

// remember records which message this chat's board lives in, and what it draws.
//
// A failed write is logged rather than answered: the message is already on the
// screen, and the cost of a lost id is one stale board above the next one, not a
// person seeing nothing.
// remember records which message a chat's screen is, and answers whether the store took
// it. A caller that is about to act on the answer — deleting the screen it replaces —
// needs to know: without the new id on record, a restart repaints the old message and the
// chat holds two.
func (b *Board) remember(chatID, messageID int64, page Page) error {
	if messageID == 0 {
		return errors.New("bot: a message id of zero is not a screen")
	}

	b.mu.Lock()
	b.shown[chatID] = fingerprint(page)
	b.mu.Unlock()

	if b.store == nil {
		return nil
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

		return err
	}

	return nil
}
