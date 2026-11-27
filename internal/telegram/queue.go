package telegram

import (
	"context"
	"errors"
	"sync"
	"time"
)

// The queue's defaults.
const (
	// DefaultInterval is the least time between two messages into one chat.
	//
	// Telegram's documented guidance is about one message a second in a chat and
	// about thirty a second overall. One second is the per-chat half of it, and
	// it is what stops a farm of ten printers announcing ten things at once from
	// being read as a flood and refused with a 429 that delays the tenth anyway.
	DefaultInterval = time.Second

	// DefaultCapacity is how many sends may wait before the queue starts
	// refusing. A bounded queue is the point: a caller that cannot enqueue is a
	// caller that learns, where an unbounded queue is a memory leak with a
	// plausible story.
	DefaultCapacity = 256
)

// The refusals a caller can meet when enqueueing.
var (
	// ErrQueueFull reports a full queue. The caller should let the message go:
	// an announcement nobody could deliver in time is worth less than the
	// printer read that is still running.
	ErrQueueFull = errors.New("telegram: the send queue is full")

	// ErrQueueClosed reports a queue whose run has ended.
	ErrQueueClosed = errors.New("telegram: the send queue is closed")
)

// Job is one thing to send. It takes the context the queue runs under and
// answers what the server said, so a job that opened a board message can learn
// the message id it was given.
type Job func(ctx context.Context) (Message, error)

// Sender is what a queue sends through. *Client satisfies it.
type Sender interface {
	SendMessage(ctx context.Context, params SendMessageParams) (Message, error)
	EditMessageText(ctx context.Context, params EditMessageTextParams) (Message, error)
}

// QueueOptions is how a queue is built.
type QueueOptions struct {
	// Interval is the least time between two messages into one chat. Zero takes
	// DefaultInterval.
	Interval time.Duration
	// Capacity is how many jobs may wait. Zero takes DefaultCapacity.
	Capacity int
	// Now is the clock. Nil takes time.Now.
	Now func() time.Time
	// Logf takes one line per failure transition, and nil logs nothing.
	Logf func(format string, args ...any)
}

// Queue sends jobs one at a time, never sooner than Interval apart per chat, and
// never on the caller's goroutine.
//
// # Why a queue at all
//
// The watch compares printer readings on its own goroutine and a subscription
// callback must never wait. Sending is a network call to somebody else's server:
// it can take a second, it can be refused, it can be held by a rate limit. So a
// caller hands the message over and is done, and this goroutine owns the waiting.
//
// # Why per chat and not first in first out
//
// A chat that has just been sent to is blocked for Interval. In one FIFO that
// blocked the head of the queue and every other chat behind it, so a farm
// announcement to five chats took five seconds to reach the fifth for no reason
// but the first. Here the queue scans for the first job whose chat is ready, so
// five chats are five sends in one second and the sixth message to the same chat
// is the one that waits.
//
// # What is logged
//
// A transition, not a tick: the first failure and then only a failure whose text
// differs, and one line when sending works again. A Telegram outage that lasts an
// hour is a handful of lines, not one per message.
type Queue struct {
	client   Sender
	interval time.Duration
	capacity int
	now      func() time.Time
	logf     func(format string, args ...any)

	mu       sync.Mutex
	jobs     []queued
	next     map[int64]time.Time
	closed   bool
	failure  string
	sent     int
	failed   int
	refused  int
	lastSent time.Time
	wake     chan struct{}
}

// queued is one job and the chat it is for.
type queued struct {
	chat int64
	do   Job
}

// NewQueue builds a queue over one sender.
func NewQueue(client Sender, options QueueOptions) *Queue {
	if options.Interval <= 0 {
		options.Interval = DefaultInterval
	}

	if options.Capacity <= 0 {
		options.Capacity = DefaultCapacity
	}

	if options.Now == nil {
		options.Now = time.Now
	}

	if options.Logf == nil {
		options.Logf = func(string, ...any) {}
	}

	return &Queue{
		client:   client,
		interval: options.Interval,
		capacity: options.Capacity,
		now:      options.Now,
		logf:     options.Logf,
		next:     map[int64]time.Time{},
		wake:     make(chan struct{}, 1),
	}
}

// Send posts one message into one chat. It answers as soon as the job is queued,
// which is what keeps a printer read off a network call's clock.
func (q *Queue) Send(chatID int64, text string, markup *InlineKeyboardMarkup) error {
	return q.Enqueue(chatID, func(ctx context.Context) (Message, error) {
		return q.client.SendMessage(ctx, SendMessageParams{
			ChatID:      chatID,
			Text:        text,
			ReplyMarkup: markup,
		})
	})
}

// Edit replaces the text of a message this bot sent.
func (q *Queue) Edit(chatID, messageID int64, text string, markup *InlineKeyboardMarkup) error {
	return q.Enqueue(chatID, func(ctx context.Context) (Message, error) {
		return q.client.EditMessageText(ctx, EditMessageTextParams{
			ChatID:      chatID,
			MessageID:   messageID,
			Text:        text,
			ReplyMarkup: markup,
		})
	})
}

// Enqueue adds one job. It never waits: a full queue is a refusal, and a closed
// one is a refusal, because a caller that blocked here would be a caller holding
// the watch.
func (q *Queue) Enqueue(chatID int64, do Job) error {
	q.mu.Lock()

	switch {
	case q.closed:
		q.mu.Unlock()

		return ErrQueueClosed
	case len(q.jobs) >= q.capacity:
		q.refused++
		q.mu.Unlock()

		return ErrQueueFull
	}

	q.jobs = append(q.jobs, queued{chat: chatID, do: do})
	q.mu.Unlock()

	select {
	case q.wake <- struct{}{}:
	default:
	}

	return nil
}

// Run sends queued jobs until ctx ends.
func (q *Queue) Run(ctx context.Context) {
	for {
		job, wait, ready := q.take(q.now())

		if !ready {
			var timer <-chan time.Time
			if wait > 0 {
				timer = time.After(wait)
			}

			select {
			case <-ctx.Done():
				q.close()

				return
			case <-q.wake:
			case <-timer:
			}

			continue
		}

		_, err := job.do(ctx)

		q.finish(job.chat, err)

		if ctx.Err() != nil {
			q.close()

			return
		}
	}
}

// take answers the next job whose chat is ready, or how long to wait for one, or
// that there is nothing to do at all.
func (q *Queue) take(now time.Time) (queued, time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.jobs) == 0 {
		return queued{}, 0, false
	}

	var (
		earliest = q.interval
		found    = -1
	)

	for index, job := range q.jobs {
		at, known := q.next[job.chat]

		if !known || !now.Before(at) {
			found = index
			break
		}

		if wait := at.Sub(now); wait < earliest {
			earliest = wait
		}
	}

	if found < 0 {
		if earliest <= 0 {
			earliest = time.Millisecond
		}

		return queued{}, earliest, false
	}

	job := q.jobs[found]
	q.jobs = append(q.jobs[:found], q.jobs[found+1:]...)

	return job, 0, true
}

// finish records one attempt: the next moment its chat may be sent to, and the
// one line a failure transition earns.
func (q *Queue) finish(chatID int64, err error) {
	now := q.now()

	q.mu.Lock()
	defer q.mu.Unlock()

	q.next[chatID] = now.Add(q.interval)

	if err == nil {
		q.sent++
		q.lastSent = now

		if q.failure != "" {
			q.failure = ""
			q.logf("telegram: sending works again")
		}

		return
	}

	q.failed++

	text := err.Error()
	if text == q.failure {
		return
	}

	q.failure = text

	q.logf("telegram: %s", text)
}

// close marks the queue closed so a caller enqueueing after the run ended is
// told, rather than filling a queue nobody reads.
func (q *Queue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.closed = true
	q.jobs = nil
}

// Pending is how many jobs are waiting, for a status answer and a test.
func (q *Queue) Pending() int {
	q.mu.Lock()
	defer q.mu.Unlock()

	return len(q.jobs)
}

// Counts is what this queue has done since it was built.
type Counts struct {
	Sent     int
	Failed   int
	Refused  int
	Pending  int
	LastSent time.Time
}

// Counts answers what the queue has done.
func (q *Queue) Counts() Counts {
	q.mu.Lock()
	defer q.mu.Unlock()

	return Counts{
		Sent:     q.sent,
		Failed:   q.failed,
		Refused:  q.refused,
		Pending:  len(q.jobs),
		LastSent: q.lastSent,
	}
}
