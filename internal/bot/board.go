package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Board is the messages a chat holds: one console, and one per printer.
//
// # One console, one message per printer
//
// A chat holds one console and one message per printer. The console is the chat's own
// screen — the menu, the fleet, the prints that ended, the alerts, the people — and a
// command typed in the chat is answered there. A printer's card lives in that printer's
// own message, posted the first time the chat saw the printer, pinned so it stays at the
// top, and edited for ever afterwards.
//
// Which of the two is edited and which is posted depends on the chat, and the operator
// decided it on 2026-12-11. A GROUP edits its console in place: it is a board everybody
// reads where it sits, and a message per command would bury the conversation. A
// ONE-TO-ONE chat posts a fresh console for each command and removes the one it replaces,
// because Telegram announces a message and says nothing when a message is edited — an
// edit answers only somebody who happens to be looking at that message. `docs/messages.md`
// is the authority; Chat.Fresh is the switch, and only a handler sets it. The repainter
// never does: a printer changing must not delete and repost a message under a thumb.
//
// # Where the ids live
//
// The message ids live in the module's own store, keyed by chat and by the printer
// each message is about, so a restart repaints the same messages instead of posting
// a second set for ever. An instance the operator granted no directory cannot
// remember an id: it runs, and every screen is a new message, which is worse and said
// out loud in the README.
//
// # The lines above a card
//
// In a group, what happened to a printer — a print that started, one that ended, a machine
// asking for a person, one that went quiet — is a line held above that printer's card for a
// few minutes and then dropped. The lines are written down in the store before they are shown
// (see internal/notify), and this is the one place that puts them on a message and, once the
// edit has landed, takes the rows away.
//
// A one-to-one chat is sent the same news as messages, so it draws no lines at all: the board
// asks NewsAsMessage and leaves the block out, because one event said twice is what made a
// filament dialog read twice in the operator's chat.
type Board struct {
	store  *store.Store
	queue  Queue
	client Sender
	lines  Lines
	now    func() time.Time

	// NewsAsMessage reports whether this chat receives its news as messages of its own. When it
	// does, the same sentence must not also be drawn as a line above the card: the operator read
	// "the filament doesn't match..." twice for one dialog, once as the message that buzzed and
	// once above the card. Nil keeps every chat on lines, which is what a group wants.
	NewsAsMessage func(chatID int64) bool
	logf          func(format string, args ...any)

	// shown is the fingerprint of the bytes each message last drew.
	//
	// It is what makes a repaint free when nothing changed: a card is repainted from
	// a reading that moves every couple of seconds, and an edit that would draw the
	// same text and the same keys is skipped before any call is made rather than sent
	// and refused as "message is not modified". Telegram's limit is about one edit a
	// second per chat, and a chat holding six messages that spent it on identical
	// pictures would have none left for the ones that matter.
	//
	// It is memory, not the store: after a restart the first paint of a message is
	// one edit, which either lands or answers "not modified", and both are a success.
	mu    sync.Mutex
	shown map[boardKey]string

	// live is the news this process has already drawn on a message and not yet let go:
	// the rows go as soon as the edit that carried them returns, so what keeps a line
	// above a card for its few minutes after that is this memory, and what takes it away
	// is the row's own expiry read here on every paint.
	live map[boardKey][]liveLine

	// pinWarned is the chats this process has already said it could not pin in.
	// A refusal is usually about the bot's rights in the chat, which do not change
	// on their own, so one line per chat is a report and one line per message is a
	// log nobody reads.
	pinWarned map[int64]bool
}

// boardKey names one message: the chat, and the printer whose card it is, with an
// empty device for the console.
type boardKey struct {
	chat   int64
	device string
}

// Lines is the news written down for one printer's message and not yet shown in it.
// *store.Store satisfies it through the adapter in main, so this package holds no
// queue and no outbox of its own.
type Lines interface {
	// Pending answers the rows still worth drawing at one moment, oldest first.
	Pending(chatID int64, deviceID string, at time.Time) []store.Outbox
	// Done removes the rows one paint carried. A row whose edit did not land stays.
	Done(ids []string) error
}

// NewBoard builds a board over a store which may be nil.
func NewBoard(st *store.Store, queue Queue, client Sender, logf func(format string, args ...any)) *Board {
	if logf == nil {
		logf = func(string, ...any) {}
	}

	return &Board{
		store:     st,
		queue:     queue,
		client:    client,
		now:       time.Now,
		logf:      logf,
		shown:     map[boardKey]string{},
		live:      map[boardKey][]liveLine{},
		pinWarned: map[int64]bool{},
	}
}

// WithLines gives the board the news it draws above a card, and answers the board so
// a caller can build it in one expression.
//
// It is a second call rather than a constructor argument because a module with no
// data directory has no lines to draw: nothing was written down anywhere, so the
// board is built without one and a card is just its card.
func (b *Board) WithLines(lines Lines) *Board {
	b.lines = lines

	return b
}

// View answers the message id and screen a chat holds for one message: the console
// when device is empty, and that printer's message when it names one.
func (b *Board) View(chatID int64, device string) (store.View, bool) {
	if b.store == nil {
		return store.View{}, false
	}

	return b.store.Doc().ViewFor(chatID, device)
}

// ViewForMessage answers which message of a chat one id is, which is how a press
// finds out whether it came from the console or from a printer's card.
func (b *Board) ViewForMessage(chatID, messageID int64) (store.View, bool) {
	if b.store == nil {
		return store.View{}, false
	}

	return b.store.Doc().ViewForMessage(chatID, messageID)
}

// Views is every message this bot holds, as the store holds them. It is how a
// repaint finds the chats whose message draws a printer that has just changed.
func (b *Board) Views() []store.View {
	if b.store == nil {
		return nil
	}

	return b.store.Doc().Views
}

// Paint redraws one of a chat's messages, in place.
//
// device names the message the caller means: the console when it is empty, that
// printer's card when it is not. The screen decides in the end, because a builder is
// the thing that knows what it draws — a card names its printer and lands in that
// printer's message whatever the caller guessed — and the guess only decides which
// key the repaint is coalesced under.
//
// The builder runs on the send queue's goroutine, before the edit, so a screen that
// needs a read makes it there rather than on the poll goroutine. An edit Telegram
// refuses because nothing changed is a success: this module paints the same screen
// repeatedly and a repaint is not a failure. A message the person deleted answers
// "message to edit not found", and the answer to that is one replacement, posted and
// remembered, never a stream of them.
func (b *Board) Paint(chatID int64, device string, build Builder) error {
	return b.queue.EnqueueCoalesced(chatID, coalesceKey(device), func(ctx context.Context) (telegram.Message, error) {
		page, err := build(ctx)
		if err != nil {
			if errors.Is(err, ErrNoPaint) {
				// A repaint with nothing to draw: the message is on a screen this
				// board does not redraw from a reading, so it is left exactly as it is.
				return telegram.Message{}, nil
			}

			b.logf("the screen for chat %d could not be built: %v", chatID, err)

			return telegram.Message{}, err
		}

		target := device
		if page.Device != "" {
			target = page.Device
		}

		return b.paint(ctx, chatID, target, page)
	})
}

// Repost draws a screen as a NEW message, replacing the one the chat held for it.
//
// A person's chat can lose this module's messages without the module hearing a word:
// Telegram sends a bot no event when somebody clears their history, and an edit to a
// message they have hidden still answers success. So a request for a card — a press on
// the printer, or /card — posts it rather than editing it, and the answer is visible
// whatever became of the last one. The message it replaces is deleted when Telegram
// still has it, and the new one is pinned exactly as a first post is.
func (b *Board) Repost(chatID int64, device string, build Builder) error {
	return b.queue.EnqueueCoalesced(chatID, coalesceKey(device), func(ctx context.Context) (telegram.Message, error) {
		page, err := build(ctx)
		if err != nil {
			if errors.Is(err, ErrNoPaint) {
				return telegram.Message{}, nil
			}

			b.logf("the screen for chat %d could not be built: %v", chatID, err)

			return telegram.Message{}, err
		}

		target := device
		if page.Device != "" {
			target = page.Device
		}

		if page.Device == "" {
			// A screen that does not name a printer has no message of its own to
			// replace: the page for a machine that has left the farm is drawn where
			// the press came from, as it always was.
			return b.paint(ctx, chatID, target, page)
		}

		// The replacement is posted first and the one it replaces removed after it, so a send
		// that fails leaves the old card in place rather than a chat with none. The view is
		// forgotten first, which is what makes paint post instead of edit; it records the new
		// id itself.
		held, known := b.View(chatID, target)

		if b.store != nil {
			if err := b.store.Update(func(doc *store.Document) error {
				doc.ForgetView(chatID, target)

				return nil
			}); err != nil {
				b.logf("the message id chat %d held for printer %q could not be forgotten: %v", chatID, target, err)
			}
		}

		b.mu.Lock()
		delete(b.shown, boardKey{chat: chatID, device: target})
		b.mu.Unlock()

		posted, err := b.paint(ctx, chatID, target, page)
		if err != nil {
			return posted, err
		}

		if known && held.MessageID != 0 {
			if err := b.client.DeleteMessage(ctx, chatID, held.MessageID); err != nil {
				// A message the person already cleared is not a failure: the new one is posted.
				b.logf("the message chat %d held for printer %q could not be removed: %v",
					chatID, target, err)
			}
		}

		return posted, nil
	})
}

// RepostConsole answers with a screen as a new message in the chat, replacing the console
// this chat held.
//
// The edit model assumes a person is looking at the console. In a group they are: it is
// the board everybody reads and it stays where it was posted. In a one-to-one chat they
// are not — the console is as old as the conversation, Telegram tells nobody when a
// message they already hold changes, and no call moves a message to the bottom. So a
// private chat's answers are posted where the person is looking, and the screen they
// replace is removed so the conversation still holds exactly one.
//
// A screen that names a printer is still an edit of that printer's message: those are
// pinned, they are what a person watches, and they do not move.
func (b *Board) RepostConsole(chatID int64, build Builder) error {
	// A key of its own. A repaint of the console waits under the console's key and would replace
	// a pending answer with an edit of the message that answer exists to replace, which is the
	// failure the fresh console was built to end.
	return b.queue.EnqueueCoalesced(chatID, coalesceKey("")+":fresh", func(ctx context.Context) (telegram.Message, error) {
		page, err := build(ctx)
		if err != nil {
			if errors.Is(err, ErrNoPaint) {
				return telegram.Message{}, nil
			}

			b.logf("the screen for chat %d could not be built: %v", chatID, err)

			return telegram.Message{}, err
		}

		if page.Device != "" {
			return b.paint(ctx, chatID, page.Device, page)
		}

		// Posted before the one it replaces is removed, so a failed send leaves the last answer
		// in the chat instead of a chat with none.
		held, known := b.View(chatID, "")

		if b.store != nil {
			if err := b.store.Update(func(doc *store.Document) error {
				doc.ForgetView(chatID, "")

				return nil
			}); err != nil {
				b.logf("the console message id chat %d held could not be forgotten: %v", chatID, err)
			}
		}

		b.mu.Lock()
		delete(b.shown, boardKey{chat: chatID, device: ""})
		b.mu.Unlock()

		posted, err := b.paint(ctx, chatID, "", page)
		if err != nil {
			return posted, err
		}

		if known && held.MessageID != 0 {
			if err := b.client.DeleteMessage(ctx, chatID, held.MessageID); err != nil {
				// A console the person already cleared is not a failure: the new answer is posted.
				b.logf("the console chat %d held could not be removed: %v", chatID, err)
			}
		}

		return posted, nil
	})
}

// paint is the edit itself, once the screen is built and the message it belongs in is
// known. It runs on the send queue's goroutine.
func (b *Board) paint(ctx context.Context, chatID int64, device string, page Page) (telegram.Message, error) {
	text, drawn, carried := b.composed(chatID, device, page)

	held, known := b.View(chatID, device)

	if known && held.MessageID != 0 && b.same(chatID, device, text, page.Keys) {
		// The message already shows these exact bytes. Nothing is sent: an edit here
		// would be refused as "not modified" at best, and would spend this chat's one
		// edit a second at worst. The lines it carries are in it, so they are done.
		b.delivered(chatID, carried)

		return telegram.Message{MessageID: held.MessageID, Chat: telegram.Chat{ID: chatID}}, nil
	}

	if known && held.MessageID != 0 {
		edited, err := b.client.EditMessageText(ctx, telegram.EditMessageTextParams{
			ChatID:      chatID,
			MessageID:   held.MessageID,
			Text:        text,
			ReplyMarkup: page.Keys,
		})
		if err == nil {
			b.remember(chatID, device, edited.MessageID, page, drawn)
			b.delivered(chatID, carried)

			return edited, nil
		}

		if telegram.IsNotModified(err) {
			b.remember(chatID, device, held.MessageID, page, drawn)
			b.delivered(chatID, carried)

			return telegram.Message{MessageID: held.MessageID, Chat: telegram.Chat{ID: chatID}}, nil
		}

		if !telegram.IsEditImpossible(err) {
			// A timeout, a 429, a server error: the message is still there and the
			// next repaint will try again. Posting a new one here is what turned a
			// two-minute network blip into three stray messages in a farmer's chat,
			// each a stale copy of a card he was already reading.
			return telegram.Message{MessageID: held.MessageID, Chat: telegram.Chat{ID: chatID}}, err
		}

		b.logf("the message for chat %d and printer %q can no longer be edited, so a new one is posted: %v",
			chatID, device, err)
	}

	sent, err := b.client.SendMessage(ctx, telegram.SendMessageParams{
		ChatID:      chatID,
		Text:        text,
		ReplyMarkup: page.Keys,
	})
	if err != nil {
		return sent, err
	}

	if sent.MessageID != 0 {
		_ = b.remember(chatID, device, sent.MessageID, page, drawn)
		b.delivered(chatID, carried)
	}

	// A printer's message is pinned where it was posted, so the card of a machine
	// somebody is watching stays at the top of the chat instead of being pushed up
	// by the conversation. The console is not pinned: it is where a person's
	// commands are answered, and pinning it would put a second thing at the top of
	// the chat to compete with the cards, which are the point.
	if device != "" {
		b.pin(ctx, chatID, sent.MessageID)
	}

	return sent, nil
}

// pin holds one printer's message at the top of its chat, and tolerates a refusal.
//
// Telegram refuses a pin when the bot may not manage pinned messages in that chat,
// and when the chat already holds as many as it allows. Neither is a reason to stop
// drawing the card: the message is posted, it is being edited, and the person sees
// it. So a refusal is one line per chat and the paint carries on. Nothing is ever
// unpinned — an old card that stays pinned is the same card, still current.
func (b *Board) pin(ctx context.Context, chatID, messageID int64) {
	if b.client == nil || messageID == 0 {
		return
	}

	if err := b.client.PinMessage(ctx, chatID, messageID); err != nil {
		b.mu.Lock()
		warned := b.pinWarned[chatID]
		b.pinWarned[chatID] = true
		b.mu.Unlock()

		if warned {
			return
		}

		b.logf("the message for printer in chat %d could not be pinned, and the card is drawn anyway: %v",
			chatID, err)
	}
}

// newsByMessage reports whether this chat is sent its news as messages, which is what decides
// whether a line belongs above the screen as well.
func (b *Board) newsByMessage(chatID int64) bool {
	return b.NewsAsMessage != nil && b.NewsAsMessage(chatID)
}

// liveLine is one line this process has drawn on one message, and when it stops being
// news.
type liveLine struct {
	id    string
	text  string
	until time.Time
}

// composed is what one message will say: the news that belongs above it, then the
// screen. It answers the text, the fingerprint of it so the caller compares the bytes
// it is about to draw rather than the page it started from, and the rows this paint
// took up.
func (b *Board) composed(chatID int64, device string, page Page) (string, string, []string) {
	text := page.Text

	var carried []string

	if b.lines != nil && !b.newsByMessage(chatID) {
		// The screen has the room the news does not: a message is 4096 characters and a
		// fleet of ten printers is close to it, so the block is measured against what
		// the screen left rather than added and sent to be refused.
		block, ids := b.linesAbove(chatID, devicesShown(device, page), telegram.MaxText-len([]rune(text))-2)
		carried = ids

		if block != "" {
			text = block + "\n\n" + text
		}
	}

	return text, fingerprint(text, page.Keys), carried
}

// devicesShown is every printer one message draws: the ones a screen listing the farm
// shows, one a card names, or the printer whose message this is. It is what decides
// whose news is written above that message.
func devicesShown(device string, page Page) []string {
	if len(page.Shows) > 0 {
		return page.Shows
	}

	if page.Device != "" {
		return []string{page.Device}
	}

	if device != "" {
		return []string{device}
	}

	return nil
}

// linesAbove answers the news one message carries, newest last: what has been written
// down and not yet drawn for every printer this message shows, and what this process
// has already drawn and not yet let go.
//
// The memory it reads is keyed by the printer and not by the message, so the console and
// a card that both show one machine read the same rows and the same memory: that is what
// stops the two of them disagreeing for the minutes a line lives. A row is dropped the
// moment the edit carrying it returns — the durability half, and what keeps a dead
// process's line from waiting for ever — and the line then lives in this process's memory
// until the row's own moment. A restart therefore clears a line somebody was still
// reading, which is the honest cost of a few minutes of news: it is said in the changelog
// rather than papered over with a second record on disk.
//
// budget is the characters there are for the block. A line that does not fit is left out
// and its row is left in place, so a later paint with more room draws it: a screen
// Telegram refused because it was too long is worse than a line that arrives a minute
// late.
func (b *Board) linesAbove(chatID int64, devices []string, budget int) (string, []string) {
	if len(devices) == 0 || budget <= 0 {
		return "", nil
	}

	now := b.now()

	b.mu.Lock()
	defer b.mu.Unlock()

	var (
		block   strings.Builder
		carried []string
		drawn   int
	)

	for _, device := range devices {
		key := boardKey{chat: chatID, device: device}

		kept := make([]liveLine, 0, len(b.live[key])+1)
		known := make(map[string]bool, len(b.live[key])+1)

		for _, line := range b.live[key] {
			if !line.until.IsZero() && !now.Before(line.until) {
				continue
			}

			kept = append(kept, line)
			known[line.id] = true
		}

		fresh := make([]liveLine, 0, 1)

		for _, row := range b.lines.Pending(chatID, device, now) {
			if known[row.ID] {
				continue
			}

			fresh = append(fresh, liveLine{id: row.ID, text: row.Text, until: row.Until})
			known[row.ID] = true
		}

		b.live[key] = append(kept, fresh...)

		for index, line := range b.live[key] {
			cost := len([]rune(line.text))
			if drawn > 0 {
				cost++
			}

			if drawn+cost > budget {
				continue
			}

			if drawn > 0 {
				block.WriteString("\n")
			}

			block.WriteString(line.text)
			drawn += cost

			// Only a row this paint took up from the store is taken away: the ones that
			// were already in memory have had their row dropped by the paint that drew
			// them, and one left out for want of room must stay for the next paint.
			if index >= len(kept) {
				carried = append(carried, line.id)
			}
		}
	}

	return block.String(), carried
}

// delivered takes away the rows a paint carried, after the edit that carried them
// returned. A failure here is one line: the message shows the line, and the cost of a
// row that stays is the same line drawn once more.
func (b *Board) delivered(chatID int64, ids []string) {
	if len(ids) == 0 || b.lines == nil {
		return
	}

	if err := b.lines.Done(ids); err != nil {
		b.logf("chat %d has the line, but the record of it could not be cleared: %v", chatID, err)
	}
}

// same reports whether a message already draws these bytes.
func (b *Board) same(chatID int64, device, text string, keys *telegram.InlineKeyboardMarkup) bool {
	held := fingerprint(text, keys)

	b.mu.Lock()
	defer b.mu.Unlock()

	shown, known := b.shown[boardKey{chat: chatID, device: device}]

	return known && shown == held
}

// coalesceKey is the queue key one message's paint is folded under.
//
// A console repaint and a printer's repaint are different jobs, so a burst on three
// printers is three messages repainted once each rather than one message repainted
// three times with the picture of whichever arrived last.
func coalesceKey(device string) string {
	if device == "" {
		return "console"
	}

	return "printer:" + device
}

// fingerprint is what a message would put on the screen: the text and the keys,
// serialised, so a repaint of the same picture compares equal.
func fingerprint(text string, keys *telegram.InlineKeyboardMarkup) string {
	drawn := ""

	if keys != nil {
		if raw, err := json.Marshal(keys); err == nil {
			drawn = string(raw)
		}
	}

	return text + "\x00" + drawn
}

// remember records which message one screen lives in, and what it draws.
//
// A failed write is logged rather than answered: the message is already on the
// screen, and the cost of a lost id is one stale message above the next one, not a
// person seeing nothing.
func (b *Board) remember(chatID int64, device string, messageID int64, page Page, drawn string) error {
	if messageID == 0 {
		return errors.New("bot: a message id of zero is not a message")
	}

	b.mu.Lock()
	b.shown[boardKey{chat: chatID, device: device}] = drawn
	b.mu.Unlock()

	if b.store == nil {
		return nil
	}

	err := b.store.Update(func(doc *store.Document) error {
		doc.SetView(store.View{
			ChatID:    chatID,
			MessageID: messageID,
			Screen:    page.Screen,
			Device:    device,
			Person:    page.Person,
			EditedAt:  b.now().UTC(),
		})

		return nil
	})
	if err != nil {
		b.logf("the message id for chat %d and printer %q was not saved: %v", chatID, device, err)

		return err
	}

	return nil
}

// describe is a message's owner in a log line: the console, or which printer.
func describe(device string) string {
	if device == "" {
		return "the console"
	}

	return fmt.Sprintf("printer %q", device)
}
