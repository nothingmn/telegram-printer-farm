package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/bot"
	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// rigSent is what actually left the process: every message posted, every message edited,
// and every pin. Nothing here is a double except the far end of the wire.
type rigSent struct {
	mu    sync.Mutex
	sent  []telegram.SendMessageParams
	edits []telegram.EditMessageTextParams
	pins  []int64
	next  int64
}

func (s *rigSent) SendMessage(_ context.Context, params telegram.SendMessageParams) (telegram.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.next++
	s.sent = append(s.sent, params)

	return telegram.Message{MessageID: s.next, Chat: telegram.Chat{ID: params.ChatID}}, nil
}

func (s *rigSent) EditMessageText(_ context.Context, params telegram.EditMessageTextParams) (telegram.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.edits = append(s.edits, params)

	return telegram.Message{MessageID: params.MessageID, Chat: telegram.Chat{ID: params.ChatID}}, nil
}

func (s *rigSent) AnswerCallbackQuery(context.Context, telegram.AnswerCallbackQueryParams) error {
	return nil
}

func (s *rigSent) DeleteMessage(context.Context, int64, int64) error { return nil }

func (s *rigSent) ClearButtons(context.Context, int64, int64) error { return nil }

func (s *rigSent) PinMessage(_ context.Context, _ int64, messageID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.pins = append(s.pins, messageID)

	return nil
}

func (s *rigSent) messages() []telegram.SendMessageParams {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]telegram.SendMessageParams(nil), s.sent...)
}

// drew is the last text this printer's message was given: the edit if there was one,
// and the message it was posted as otherwise. The first paint of a card is a send, and
// every one after it is an edit, so a test about what the message says asks this.
func (s *rigSent) drew() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.edits) > 0 {
		return s.edits[len(s.edits)-1].Text
	}

	if len(s.sent) > 0 {
		return s.sent[len(s.sent)-1].Text
	}

	return ""
}

func (s *rigSent) edited() []telegram.EditMessageTextParams {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]telegram.EditMessageTextParams(nil), s.edits...)
}

// rigQueue runs a job as it is enqueued, so a paint is on the message by the time the
// notice returns. It is what a test needs to be able to assert one thing at a time; the
// real queue's coalescing is internal/telegram's own test.
type rigQueue struct{}

func (rigQueue) Enqueue(_ int64, job telegram.Job) error {
	_, err := job(context.Background())

	return err
}

func (rigQueue) EnqueueCoalesced(chatID int64, _ string, job telegram.Job) error {
	return rigQueue{}.Enqueue(chatID, job)
}

// rig is the notification path as main.go composes it: a store with a bound chat, the
// real notifier, the real board, and a sink where the message lands.
//
// The one thing it stands in for is the repainter: instead of marking a message dirty
// and painting it on the queue's clock, a notice paints that printer's card at once, so
// the test is about what the line does to the message rather than about when.
type rig struct {
	sink   *rigSent
	board  *bot.Board
	store  *store.Store
	notify *notify.Notifier
	chatID int64
}

const rigChat = 100000001

// newRig builds one over a directory, so a second rig can be built on the same store and
// stand for a restart.
func newRig(t *testing.T, st *store.Store) *rig {
	t.Helper()

	sink := &rigSent{}
	board := bot.NewBoard(st, rigQueue{}, sink, t.Logf).WithLines(storeLines{st})

	held := &rig{sink: sink, board: board, store: st, chatID: rigChat}

	held.notify = notify.New(notify.Options{
		FarmName: "Robs Home",
		Chats:    func() []int64 { return st.Doc().FarmChats() },
		Volume:   st.Doc().Volume,
		Muted:    st.Doc().Muted,
		Code:     func(string) string { return "abcd1234" },
		Outbox:   storeOutbox{st},
		SpeaksIn: func(chatID int64) bool { return st.Doc().SpeaksIn(chatID) },
		Logf:     t.Logf,
	}, paintAt{board})

	return held
}

// paintAt is lineNotice with the repainter's clock taken out: it draws the printer's card
// now, which is what a mark would eventually ask the repainter to do.
type paintAt struct{ board *bot.Board }

func (p paintAt) Notice(chatID int64, deviceID string) {
	err := p.board.Paint(chatID, deviceID, func(context.Context) (bot.Page, error) {
		return bot.Page{Screen: store.ScreenCard, Text: "the card of " + deviceID, Device: deviceID}, nil
	})
	if err != nil {
		panic(err)
	}
}

// withChat is a store with one bound chat, which is what every install has before a
// message is drawn.
func withChat(t *testing.T) *store.Store {
	t.Helper()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	if err := st.Update(func(doc *store.Document) error {
		return doc.AddChat(store.Chat{ID: rigChat, Title: "Robs Home", Kind: "private"})
	}); err != nil {
		t.Fatalf("bind the chat: %v", err)
	}

	return st
}

// TestAFinishedPrintIsALineInThePrintersMessage is the sentence this module exists to
// say, and the shape this release gives it: the print settles, the printer's own message
// is edited, and nothing is posted into the chat.
//
// It is deliberately the test the three earlier failures lacked. Each of those was found
// from a phone, because every test here asserted a specific way of failing — no audience,
// an unfiltered volume, a refused job — and none asserted delivery.
func TestAFinishedPrintIsALineInThePrintersMessage(t *testing.T) {
	st := withChat(t)
	held := newRig(t, st)

	held.notify.Announce(events.Event{
		Kind:          events.JobSettled,
		DeviceID:      "0ddba11c",
		Name:          "Hermes MK4",
		File:          "3xno11_FenceToppers_0.4n_0.2mm_PETG_MK4IS_17h55m.gcode",
		Outcome:       events.OutcomeFinished,
		Printing:      3*time.Hour + 11*time.Minute,
		PrintingKnown: true,
	})

	// The first paint of a printer's card posts it, and pins it. That is the only send.
	if sent := held.sink.messages(); len(sent) != 1 {
		t.Fatalf("%d messages were posted, want the one the card is", len(sent))
	}

	if sent := held.sink.messages()[0]; sent.ChatID != rigChat {
		t.Fatalf("the card went to chat %d, not the bound chat", sent.ChatID)
	}

	last := held.sink.drew()

	if !strings.Contains(last, "✔ Hermes MK4 finished") {
		t.Fatalf("the message reads %q", last)
	}

	if !strings.Contains(last, "3h 11m") {
		t.Fatalf("the message does not say how long it printed: %q", last)
	}

	if !strings.Contains(last, "the card of 0ddba11c") {
		t.Fatalf("the line was drawn instead of the card: %q", last)
	}

	// The line is above the card, which is the shape the operator asked for.
	if strings.Index(last, "✔") > strings.Index(last, "the card of") {
		t.Fatalf("the line is under the card: %q", last)
	}

	// And the row has gone, because the edit that carried it returned.
	if rows := st.Doc().Outbox; len(rows) != 0 {
		t.Fatalf("the line is still written down after a message carried it: %+v", rows)
	}
}

// TestAFailedPrintIsALineThatSaysFailed holds the other outcome, because a module that
// only says how prints succeed is a module that lies by silence.
func TestAFailedPrintIsALineThatSaysFailed(t *testing.T) {
	held := newRig(t, withChat(t))

	held.notify.Announce(events.Event{
		Kind:          events.JobSettled,
		DeviceID:      "0ddba11c",
		Name:          "Hermes MK4",
		File:          "fence.gcode",
		Outcome:       events.OutcomeFailed,
		Progress:      63,
		ProgressKnown: true,
	})

	if last := held.sink.drew(); !strings.Contains(last, "failed") {
		t.Fatalf("a failed print reads %q", last)
	}

	if sent := len(held.sink.messages()); sent != 1 {
		t.Fatalf("%d messages were posted, want the card's one", sent)
	}
}

// TestALineThatNeverReachedAMessageSurvivesTheProcessThatQueuedIt is 2026-12-02 end to
// end, in the shape it takes now: the row was written down, the process that wrote it was
// killed before any message carried it, and the next process drew it and cleared it.
func TestALineThatNeverReachedAMessageSurvivesTheProcessThatQueuedIt(t *testing.T) {
	dir := t.TempDir()

	first, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	if err = first.Update(func(doc *store.Document) error {
		return doc.AddChat(store.Chat{ID: rigChat, Title: "Robs Home", Kind: "private"})
	}); err != nil {
		t.Fatalf("bind the chat: %v", err)
	}

	// A notifier with no line at all: the row is written down and nothing is asked to
	// draw it, which is exactly the instant a kill lands in.
	written := notify.New(notify.Options{
		FarmName: "Robs Home",
		Chats:    func() []int64 { return first.Doc().FarmChats() },
		Volume:   first.Doc().Volume,
		Muted:    first.Doc().Muted,
		Outbox:   storeOutbox{first},
		Logf:     t.Logf,
	}, nil)

	written.Announce(events.Event{
		Kind:     events.JobSettled,
		DeviceID: "0ddba11c",
		JobID:    "job-7",
		Name:     "Hermes MK4",
		File:     "fence.gcode",
		Outcome:  events.OutcomeFinished,
	})

	stopped := first.Doc().Outbox
	if len(stopped) != 1 {
		t.Fatalf("%d rows are written down, want 1", len(stopped))
	}

	if stopped[0].JobID != "job-7" || stopped[0].ChatID != rigChat || stopped[0].DeviceID != "0ddba11c" {
		t.Fatalf("the row that survived reads %+v", stopped[0])
	}

	// The next process: the same directory, and the resume main.go runs at start-up.
	second, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen the store: %v", err)
	}

	restarted := newRig(t, second)

	replayed, dropped := restarted.notify.Resume()
	if replayed != 1 || dropped != 0 {
		t.Fatalf("the resume replayed %d and dropped %d, want 1 and none", replayed, dropped)
	}

	if last := restarted.sink.drew(); !strings.Contains(last, "✔ Hermes MK4 finished") {
		t.Fatalf("the line that survived the restart reads %q", last)
	}

	// And the row goes only once the edit carrying it returned.
	if rows := second.Doc().Outbox; len(rows) != 0 {
		t.Fatalf("the delivered line is still written down: %+v", rows)
	}
}

// TestAVolumeOfOffIsSilentAndABoundChatStillGetsItsCard keeps the two settings apart: the
// volume is about what this chat is told, and a card it opens itself is always drawn.
func TestAVolumeOfOffIsSilentAndABoundChatStillGetsItsCard(t *testing.T) {
	st := withChat(t)

	if err := st.Update(func(doc *store.Document) error {
		return doc.SetVolume(rigChat, store.VolumeOff)
	}); err != nil {
		t.Fatalf("set the volume: %v", err)
	}

	held := newRig(t, st)

	held.notify.Announce(events.Event{
		Kind:     events.JobStarted,
		DeviceID: "0ddba11c",
		Name:     "Hermes MK4",
		File:     "fence.gcode",
	})

	if rows := st.Doc().Outbox; len(rows) != 0 {
		t.Fatalf("a chat on off was written a line: %+v", rows)
	}

	if sent := len(held.sink.messages()); sent != 0 {
		t.Fatalf("%d messages were posted into a chat that asked for none", sent)
	}
}
