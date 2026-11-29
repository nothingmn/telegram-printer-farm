package main

import (
	"context"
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
		return doc.AddChat(store.Chat{ID: 502225909, Title: "Robs Home", Kind: "private"})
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
		Logf:     t.Logf,
	}, queue)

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
		DeviceID:      "07e893bb",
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

	if delivered[0].ChatID != 502225909 {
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
	if err := queue.Enqueue(502225909, func(context.Context) (telegram.Message, error) {
		return telegram.Message{}, nil
	}); err != nil {
		t.Fatalf("the repaint was not queued: %v", err)
	}

	held.Announce(events.Event{
		Kind:     events.JobSettled,
		DeviceID: "07e893bb",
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
		DeviceID:      "07e893bb",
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
