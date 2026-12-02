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
	// ErrQueueFull reports a full queue. A board repaint is the thing this
	// refuses: it is redrawn from the next reading, so losing one costs a second
	// of staleness and nothing else. A notification is never refused — see
	// enqueue — because it is the one message in this module that cannot be
	// recomputed.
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

	mu   sync.Mutex
	jobs []queued
	next map[int64]time.Time
	// notBefore is when Telegram has said it will answer again. Nothing is sent
	// before it, whatever the queue holds.
	notBefore time.Time
	closed    bool
	failure   string
	sent      int
	failed    int
	refused   int
	lastSent  time.Time
	wake      chan struct{}
}

// queued is one job and the chat it is for.
type queued struct {
	chat int64
	// keep marks a job that must not be dropped to make room: a notification.
	// Everything else in this queue can be recomputed by the caller.
	keep bool
	// key names a job that a newer one may replace. A board repaint carries one,
	// so a chat holds at most one pending repaint however fast readings arrive.
	key string
	do  Job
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
//
// A send is kept: it is how a notification travels, and a notification cannot be
// recomputed from the next reading the way a board repaint can. When the queue is
// full, a queued repaint is dropped to make room for it.
func (q *Queue) Send(chatID int64, text string, markup *InlineKeyboardMarkup) error {
	return q.SendThen(chatID, text, markup, nil)
}

// SendThen posts one message and calls receipt with what the send itself answered,
// on this queue's goroutine, after the attempt.
//
// It is how a caller that has written the message down learns it can stop holding
// it: the enqueue answers nil for a place in a queue, and only the receipt can say
// the message arrived. A receipt is not called when the job never ran — a cancel
// or a shutdown takes the queue with it — so a caller that keeps the message until
// the receipt fires loses nothing.
func (q *Queue) SendThen(chatID int64, text string, markup *InlineKeyboardMarkup, receipt func(error)) error {
	return q.enqueue(chatID, func(ctx context.Context) (Message, error) {
		message, err := q.client.SendMessage(ctx, SendMessageParams{
			ChatID:      chatID,
			Text:        text,
			ReplyMarkup: markup,
		})

		if receipt != nil {
			receipt(err)
		}

		return message, err
	}, true, "")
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
//
// This is the refusable half of the queue. A job queued here is a board repaint,
// and the board is a function of the reading it was built from: the next reading
// draws it again. That is why it is this half that gives way when the queue fills.
func (q *Queue) Enqueue(chatID int64, do Job) error {
	return q.enqueue(chatID, do, false, "")
}

// EnqueueCoalesced adds, or replaces, the one pending job for a chat and a key.
//
// A board repaint is a function of the reading it is built from, so a newer repaint
// makes an older one worthless — but a queue keeps both, sends the stale card first
// at a chat's one edit a second, and falls further behind the printer with every
// reading. Measured on a live install over two days: 19,346 sends, 1,808 failures,
// 3,356 repaints refused, and a queue that never drained. Latest wins instead, so a
// chat holds one pending repaint and the board shows the newest reading there is.
func (q *Queue) EnqueueCoalesced(chatID int64, key string, do Job) error {
	q.mu.Lock()

	if q.closed {
		q.mu.Unlock()

		return ErrQueueClosed
	}

	for index := range q.jobs {
		if q.jobs[index].chat == chatID && q.jobs[index].key == key {
			q.jobs[index].do = do
			q.mu.Unlock()

			select {
			case q.wake <- struct{}{}:
			default:
			}

			return nil
		}
	}

	q.mu.Unlock()

	return q.enqueue(chatID, do, false, key)
}

// enqueue is the whole queue's door. keep says whether this job may be dropped.
func (q *Queue) enqueue(chatID int64, do Job, keep bool, key string) error {
	q.mu.Lock()

	switch {
	case q.closed:
		q.mu.Unlock()

		return ErrQueueClosed
	case len(q.jobs) >= q.capacity:
		if !keep {
			q.refused++
			q.mu.Unlock()

			return ErrQueueFull
		}

		// The queue is full and this is a notification. A live install lost a
		// print-finished message here: the board's repaints had filled the queue,
		// and the one message that could not be recomputed was refused in favour
		// of edits nobody would ever look at twice.
		q.dropRepaintLocked()
	}

	q.jobs = append(q.jobs, queued{chat: chatID, do: do, keep: keep, key: key})
	q.mu.Unlock()

	select {
	case q.wake <- struct{}{}:
	default:
	}

	return nil
}

// dropRepaintLocked makes room by discarding the oldest job that may be dropped.
//
// It reports whether it found one. When every pending job is a notification the
// queue grows by one instead: a few messages a day is a smaller cost than a lost
// one, and notifications are the only jobs that reach this path.
func (q *Queue) dropRepaintLocked() bool {
	for index, held := range q.jobs {
		if held.keep {
			continue
		}

		q.jobs = append(q.jobs[:index], q.jobs[index+1:]...)

		return true
	}

	return false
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

		q.cooldown(err)
		q.finish(job.chat, err)

		if ctx.Err() != nil {
			q.close()

			return
		}
	}
}

// cooldown holds the whole queue when Telegram has asked for a wait.
//
// A 429 is about the bot and not about one message, so the wait it names applies to
// everything this module would send: the notification behind a rate-limited board
// edit waits with it, which is correct, Telegram said so. The waiting happens here on
// the queue's clock rather than inside the job that earned the refusal, because a
// job that slept for seventy-six minutes was a bot that sent nothing for them.
func (q *Queue) cooldown(err error) {
	var api *APIError
	if !errors.As(err, &api) || api.RetryAfter <= 0 {
		return
	}

	until := q.now().Add(time.Duration(api.RetryAfter) * time.Second)

	q.mu.Lock()
	if until.After(q.notBefore) {
		q.notBefore = until
	}
	q.mu.Unlock()

	q.logf("telegram asked for %s before its next answer; sending is held until %s",
		time.Duration(api.RetryAfter)*time.Second, until.UTC().Format(time.RFC3339))
}

// take answers the next job whose chat is ready, or how long to wait for one, or
// that there is nothing to do at all.
func (q *Queue) take(now time.Time) (queued, time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.jobs) == 0 {
		return queued{}, 0, false
	}

	if !q.notBefore.IsZero() && now.Before(q.notBefore) {
		return queued{}, q.notBefore.Sub(now), false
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
