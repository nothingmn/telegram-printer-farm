package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// sinkSender records what actually left the process. It is a telegram.Sender, so a
// queue can be built over it exactly as it is over the real client.
type sinkSender struct {
	mu   sync.Mutex
	sent []telegram.SendMessageParams
}

func (s *sinkSender) SendMessage(_ context.Context, params telegram.SendMessageParams) (telegram.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.sent = append(s.sent, params)

	return telegram.Message{MessageID: int64(len(s.sent)), Chat: telegram.Chat{ID: params.ChatID}}, nil
}

func (s *sinkSender) EditMessageText(_ context.Context, params telegram.EditMessageTextParams) (telegram.Message, error) {
	return telegram.Message{MessageID: params.MessageID, Chat: telegram.Chat{ID: params.ChatID}}, nil
}

func (s *sinkSender) messages() []telegram.SendMessageParams {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]telegram.SendMessageParams(nil), s.sent...)
}

// notificationRig is the notification path as main.go composes it: a store with a
// bound chat, the real notifier, the real queue, and a sink where the message lands.
// Nothing here is a double except the far end of the wire.
func notificationRig(t *testing.T, capacity int) (*sinkSender, *notify.Notifier, *telegram.Queue, *store.Store) {
	t.Helper()

	st, _ := withStore(t)

	if err := st.Update(func(doc *store.Document) error {
		return doc.AddChat(store.Chat{ID: 100000001, Title: "Robs Home", Kind: "private"})
	}); err != nil {
		t.Fatalf("bind the chat: %v", err)
	}

	sink := &sinkSender{}
	queue := telegram.NewQueue(sink, telegram.QueueOptions{
		Interval: time.Millisecond,
		Capacity: capacity,
		Logf:     t.Logf,
	})

	held := notify.New(notify.Options{
		FarmName: "Robs Home",
		Chats:    func() []int64 { return st.Doc().FarmChats() },
		Volume:   st.Doc().Volume,
		Muted:    st.Doc().Muted,
		Code:     func(string) string { return "abcd1234" },
		Outbox:   storeOutbox{st},
		Logf:     t.Logf,
	}, queuePoster{queue})

	return sink, held, queue, st
}

// waitForMessage blocks until the sink holds at least one message, or the test's
// patience runs out.
func waitForMessage(t *testing.T, sink *sinkSender) []telegram.SendMessageParams {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)

	for time.Now().Before(deadline) {
		if held := sink.messages(); len(held) > 0 {
			return held
		}

		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("no message reached the sink inside three seconds")

	return nil
}

// TestAFinishedPrintIsDelivered is the sentence this module exists to say, asserted
// through the real notifier and the real queue: a print settles, and a message
// arrives in the chat the operator bound.
//
// It is deliberately the test the three earlier failures lacked. Each of those was
// found from a phone, because every test here asserted a specific way of failing —
// no audience, an unfiltered volume, a refused job — and none asserted delivery.
func TestAFinishedPrintIsDelivered(t *testing.T) {
	sink, held, queue, _ := notificationRig(t, 0)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go queue.Run(ctx)

	held.Announce(events.Event{
		Kind:          events.JobSettled,
		DeviceID:      "0ddba11c",
		Name:          "Hermes MK4",
		File:          "3xno11_FenceToppers_0.4n_0.2mm_PETG_MK4IS_17h55m.gcode",
		Outcome:       events.OutcomeFinished,
		Printing:      3*time.Hour + 11*time.Minute,
		PrintingKnown: true,
	})

	delivered := waitForMessage(t, sink)

	if len(delivered) != 1 {
		t.Fatalf("%d messages were delivered, want exactly 1", len(delivered))
	}

	if delivered[0].ChatID != 100000001 {
		t.Fatalf("the message went to chat %d, not the bound chat", delivered[0].ChatID)
	}

	if !strings.HasPrefix(delivered[0].Text, "✔ Hermes MK4 finished") {
		t.Fatalf("the message reads %q", delivered[0].Text)
	}

	if !strings.Contains(delivered[0].Text, "3h 11m") {
		t.Fatalf("the message does not say how long it printed: %q", delivered[0].Text)
	}
}

// TestAFinishedPrintSurvivesAFullQueue is the same sentence under the condition that
// lost it on 2026-11-29: the board's repaints had filled the queue, and the
// notification was refused with it. A repaint can be recomputed; this cannot.
func TestAFinishedPrintSurvivesAFullQueue(t *testing.T) {
	sink, held, queue, _ := notificationRig(t, 1)

	// One repaint fills a queue of capacity one. The queue is not running yet, so
	// the repaint stays queued, exactly as a backlog of them sits during a slow
	// spell on a live instance.
	if err := queue.Enqueue(100000001, func(context.Context) (telegram.Message, error) {
		return telegram.Message{}, nil
	}); err != nil {
		t.Fatalf("the repaint was not queued: %v", err)
	}

	held.Announce(events.Event{
		Kind:     events.JobSettled,
		DeviceID: "0ddba11c",
		Name:     "Hermes MK4",
		File:     "fence.gcode",
		Outcome:  events.OutcomeFinished,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go queue.Run(ctx)

	delivered := waitForMessage(t, sink)

	if !strings.HasPrefix(delivered[0].Text, "✔ Hermes MK4 finished") {
		t.Fatalf("the message that survived the queue reads %q", delivered[0].Text)
	}
}

// TestAFailedPrintIsDeliveredAsFailed holds the other outcome, because a module that
// only announces success is a module that lies by silence.
func TestAFailedPrintIsDeliveredAsFailed(t *testing.T) {
	sink, held, queue, _ := notificationRig(t, 0)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go queue.Run(ctx)

	held.Announce(events.Event{
		Kind:          events.JobSettled,
		DeviceID:      "0ddba11c",
		Name:          "Hermes MK4",
		File:          "fence.gcode",
		Outcome:       events.OutcomeFailed,
		Progress:      63,
		ProgressKnown: true,
	})

	delivered := waitForMessage(t, sink)

	if !strings.Contains(delivered[0].Text, "failed") {
		t.Fatalf("a failed print was announced as %q", delivered[0].Text)
	}
}

// refusedSender is the far end of the wire on the afternoon of 2026-12-02: every
// send is refused with the wait Telegram named, and nothing arrives.
type refusedSender struct {
	mu       sync.Mutex
	attempts int
}

func (r *refusedSender) SendMessage(context.Context, telegram.SendMessageParams) (telegram.Message, error) {
	r.mu.Lock()
	r.attempts++
	r.mu.Unlock()

	return telegram.Message{}, errors.New("429 too many requests: retry after 11526")
}

func (r *refusedSender) EditMessageText(_ context.Context, _ telegram.EditMessageTextParams) (telegram.Message, error) {
	return telegram.Message{}, errors.New("429 too many requests: retry after 11526")
}

func (r *refusedSender) tried() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.attempts
}

// waitForAttempts blocks until the far end has been asked at least once.
func waitForAttempts(t *testing.T, sender *refusedSender, want int) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)

	for time.Now().Before(deadline) {
		if sender.tried() >= want {
			return
		}

		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("the send was attempted %d times inside three seconds, want %d", sender.tried(), want)
}

// TestANotificationSurvivesTheProcessThatQueuedIt is 2026-12-02 end to end, through
// main's own wiring: a print finished while the bot was rate-limited, the message
// was written down before it was queued, the process that queued it was killed with
// the message still waiting, and the next process delivered it.
//
// The first half is the incident. Every send was refused, the log said the message
// was sent, and the announced ledger meant nothing would ever ask again.
func TestANotificationSurvivesTheProcessThatQueuedIt(t *testing.T) {
	dir := t.TempDir()

	first, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	if err = first.Update(func(doc *store.Document) error {
		return doc.AddChat(store.Chat{ID: 100000001, Title: "Robs Home", Kind: "private"})
	}); err != nil {
		t.Fatalf("bind the chat: %v", err)
	}

	refused := &refusedSender{}
	queue := telegram.NewQueue(refused, telegram.QueueOptions{Interval: time.Millisecond, Logf: t.Logf})

	held := notify.New(notify.Options{
		FarmName: "Robs Home",
		Chats:    func() []int64 { return first.Doc().FarmChats() },
		Volume:   first.Doc().Volume,
		Muted:    first.Doc().Muted,
		Code:     func(string) string { return "abcd1234" },
		Outbox:   storeOutbox{first},
		Logf:     t.Logf,
	}, queuePoster{queue})

	ctx, cancel := context.WithCancel(context.Background())

	go queue.Run(ctx)

	held.Announce(events.Event{
		Kind:     events.JobSettled,
		DeviceID: "0ddba11c",
		JobID:    "job-7",
		Name:     "Hermes MK4",
		File:     "fence.gcode",
		Outcome:  events.OutcomeFinished,
	})

	// Telegram refused it, so the row is still there and nothing was delivered.
	waitForAttempts(t, refused, 1)

	// The process is killed with the message waiting: this is the restart, and the
	// queue's pending work and its memory die with it.
	cancel()

	stopped := first.Doc().Outbox
	if len(stopped) != 1 {
		t.Fatalf("%d rows are written down after a refused send, want 1", len(stopped))
	}

	if stopped[0].JobID != "job-7" || stopped[0].ChatID != 100000001 {
		t.Fatalf("the row that survived reads %+v", stopped[0])
	}

	// The next process: the same directory, a queue that works, and the resume at
	// start-up that main.go runs.
	second, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen the store: %v", err)
	}

	sink := &sinkSender{}
	next := telegram.NewQueue(sink, telegram.QueueOptions{Interval: time.Millisecond, Logf: t.Logf})

	restarted := notify.New(notify.Options{
		FarmName: "Robs Home",
		Chats:    func() []int64 { return second.Doc().FarmChats() },
		Volume:   second.Doc().Volume,
		Muted:    second.Doc().Muted,
		Code:     func(string) string { return "abcd1234" },
		Outbox:   storeOutbox{second},
		Logf:     t.Logf,
	}, queuePoster{next})

	replayed, dropped := restarted.Resume()

	if replayed != 1 || dropped != 0 {
		t.Fatalf("the resume replayed %d and dropped %d, want 1 and none", replayed, dropped)
	}

	nextCtx, nextCancel := context.WithCancel(context.Background())
	defer nextCancel()

	go next.Run(nextCtx)

	delivered := waitForMessage(t, sink)

	if len(delivered) != 1 {
		t.Fatalf("%d messages arrived after the restart, want 1", len(delivered))
	}

	if !strings.HasPrefix(delivered[0].Text, "✔ Hermes MK4 finished") {
		t.Fatalf("the message that survived the restart reads %q", delivered[0].Text)
	}

	if delivered[0].ChatID != 100000001 {
		t.Fatalf("the replayed message went to chat %d, not the bound chat", delivered[0].ChatID)
	}

	// And the row goes only once the send returned nil.
	deadline := time.Now().Add(3 * time.Second)

	for time.Now().Before(deadline) {
		if len(second.Doc().Outbox) == 0 {
			return
		}

		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("the delivered message is still written down: %+v", second.Doc().Outbox)
}
