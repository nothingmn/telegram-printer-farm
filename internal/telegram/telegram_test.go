package telegram_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// recorder is a sender that remembers when it was asked to send and to which
// chat, so a rate limit is a fact about times rather than about a count.
type recorder struct {
	mu    sync.Mutex
	at    []time.Time
	chats []int64

	// after is how long one send takes, so the queue's interval and the send's
	// own duration are not confused with each other.
	after time.Duration
	// fail makes every send answer this error.
	fail error
}

func (r *recorder) SendMessage(_ context.Context, params telegram.SendMessageParams) (telegram.Message, error) {
	if r.after > 0 {
		time.Sleep(r.after)
	}

	r.mu.Lock()
	r.at = append(r.at, time.Now())
	r.chats = append(r.chats, params.ChatID)
	fail := r.fail
	count := int64(len(r.at))
	r.mu.Unlock()

	if fail != nil {
		return telegram.Message{}, fail
	}

	return telegram.Message{MessageID: count, Chat: telegram.Chat{ID: params.ChatID}}, nil
}

func (r *recorder) EditMessageText(context.Context, telegram.EditMessageTextParams) (telegram.Message, error) {
	return telegram.Message{}, nil
}

func (r *recorder) sent() ([]time.Time, []int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]time.Time(nil), r.at...), append([]int64(nil), r.chats...)
}

// run starts a queue and answers a stop function that waits for it.
func run(t *testing.T, queue *telegram.Queue) func() {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)
		queue.Run(ctx)
	}()

	return func() {
		cancel()
		<-done
	}
}

// waitFor waits until a condition holds, or fails the test. It is how a test about
// timing avoids sleeping for longer than the thing it is waiting for.
func waitFor(t *testing.T, what string, limit time.Duration, holds func() bool) {
	t.Helper()

	deadline := time.Now().Add(limit)

	for time.Now().Before(deadline) {
		if holds() {
			return
		}

		time.Sleep(2 * time.Millisecond)
	}

	t.Fatalf("waited %s for %s", limit, what)
}

// TestTwoMessagesToOneChatAreASecondApart is the per-chat rate limit: Telegram's
// guidance is about one message a second in a chat, and a farm announcing ten
// things at once must not be read as a flood.
func TestTwoMessagesToOneChatAreASecondApart(t *testing.T) {
	limit := 40 * time.Millisecond

	sender := &recorder{}
	queue := telegram.NewQueue(sender, telegram.QueueOptions{Interval: limit, Logf: t.Logf})

	stop := run(t, queue)
	defer stop()

	if err := queue.Send(7, "first", nil); err != nil {
		t.Fatalf("the first message was not queued: %v", err)
	}

	if err := queue.Send(7, "second", nil); err != nil {
		t.Fatalf("the second message was not queued: %v", err)
	}

	waitFor(t, "both messages to be sent", 2*time.Second, func() bool {
		at, _ := sender.sent()

		return len(at) == 2
	})

	at, _ := sender.sent()

	if gap := at[1].Sub(at[0]); gap < limit {
		t.Fatalf("two messages into one chat were %s apart, want at least %s", gap, limit)
	}
}

// TestOneChatDoesNotBlockAnother is why the queue is not first in first out: a
// chat that has just been sent to is blocked for the interval, and the chat behind
// it in one FIFO would wait for no reason but the first.
func TestOneChatDoesNotBlockAnother(t *testing.T) {
	limit := 250 * time.Millisecond

	sender := &recorder{}
	queue := telegram.NewQueue(sender, telegram.QueueOptions{Interval: limit, Logf: t.Logf})

	stop := run(t, queue)
	defer stop()

	for _, chat := range []int64{7, 7, 8} {
		if err := queue.Send(chat, "hello", nil); err != nil {
			t.Fatalf("a message to chat %d was not queued: %v", chat, err)
		}
	}

	// The second chat's message is sent inside the first chat's interval, so the
	// third send must not be the one that waited.
	waitFor(t, "the other chat's message", limit/2, func() bool {
		_, chats := sender.sent()

		return len(chats) >= 2 && chats[1] == 8
	})
}

// TestAChatHoldsOnePendingRepaint is the flood, asserted. A board repaint is built
// from the reading it runs against, so a newer one makes an older one worthless —
// but a plain queue keeps both and sends the stale card first. On a live install that
// filled the queue with 256 pending repaints and kept it saturated for two days.
func TestAChatHoldsOnePendingRepaint(t *testing.T) {
	sink := &counter{}
	queue := telegram.NewQueue(sink, telegram.QueueOptions{Capacity: 64, Interval: time.Millisecond, Logf: t.Logf})

	// Which job ran is written on the queue's goroutine and read here, so it is an
	// atomic and not an int: the race detector is a check this repository runs, and a
	// test that fails it hides the race it was written about.
	var ran atomic.Int32

	older := func(context.Context) (telegram.Message, error) { ran.Store(1); return telegram.Message{}, nil }
	newer := func(context.Context) (telegram.Message, error) { ran.Store(2); return telegram.Message{}, nil }

	if err := queue.EnqueueCoalesced(1, "board", older); err != nil {
		t.Fatalf("the first repaint was refused: %v", err)
	}

	if err := queue.EnqueueCoalesced(1, "board", newer); err != nil {
		t.Fatalf("the second repaint was refused: %v", err)
	}

	if pending := queue.Counts().Pending; pending != 1 {
		t.Fatalf("the chat holds %d pending repaints, want 1", pending)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go queue.Run(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && ran.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}

	if got := ran.Load(); got != 2 {
		t.Fatalf("the repaint that ran was %d, want the newer one (2)", got)
	}
}

// TestTwoChatsKeepTheirOwnRepaint: coalescing is per chat and per key, so one chat
// must not swallow another's board.
func TestTwoChatsKeepTheirOwnRepaint(t *testing.T) {
	sink := &counter{}
	queue := telegram.NewQueue(sink, telegram.QueueOptions{Capacity: 64, Interval: time.Hour, Logf: t.Logf})

	paint := func(context.Context) (telegram.Message, error) { return telegram.Message{}, nil }

	if err := queue.EnqueueCoalesced(1, "board", paint); err != nil {
		t.Fatalf("chat 1: %v", err)
	}

	if err := queue.EnqueueCoalesced(2, "board", paint); err != nil {
		t.Fatalf("chat 2: %v", err)
	}

	if pending := queue.Counts().Pending; pending != 2 {
		t.Fatalf("two chats hold %d pending repaints, want 2", pending)
	}
}

// rateLimited answers every call with a 429 that names a wait, and counts the calls
// so a test can see how many got through.
type rateLimited struct {
	calls int32
	after int
}

func (r *rateLimited) refuse() error {
	atomic.AddInt32(&r.calls, 1)

	return &telegram.APIError{
		Method:      "sendMessage",
		Code:        429,
		Description: "Too Many Requests: retry after 60",
		RetryAfter:  r.after,
	}
}

func (r *rateLimited) SendMessage(context.Context, telegram.SendMessageParams) (telegram.Message, error) {
	return telegram.Message{}, r.refuse()
}

func (r *rateLimited) EditMessageText(context.Context, telegram.EditMessageTextParams) (telegram.Message, error) {
	return telegram.Message{}, r.refuse()
}

// TestA429HoldsTheWholeQueue is the defect a live install produced: Telegram answered
// a board edit with "retry after 4544", the client slept it inside that one job, and
// because the queue sends on one goroutine nothing else was sent for 76 minutes —
// a print finishing included. A 429 is about the bot, so the wait holds the queue.
func TestA429HoldsTheWholeQueue(t *testing.T) {
	sender := &rateLimited{after: 60}
	queue := telegram.NewQueue(sender, telegram.QueueOptions{Interval: time.Millisecond, Logf: t.Logf})

	if err := queue.Send(1, "first", nil); err != nil {
		t.Fatalf("first: %v", err)
	}

	if err := queue.Send(1, "second", nil); err != nil {
		t.Fatalf("second: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go queue.Run(ctx)

	time.Sleep(300 * time.Millisecond)

	if calls := atomic.LoadInt32(&sender.calls); calls != 1 {
		t.Fatalf("%d calls were made while Telegram had asked for a wait, want 1", calls)
	}
}

// TestALongRetryIsNotSleptOnInsideTheCall is the other half: the wait belongs to the
// queue's clock, not to the goroutine that would otherwise be frozen by it.
func TestALongRetryIsNotSleptOnInsideTheCall(t *testing.T) {
	answered := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)

		_, _ = io.WriteString(w, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 3600","parameters":{"retry_after":3600}}`)
	}))
	defer answered.Close()

	var slept time.Duration

	client := telegram.New("123456:token", telegram.Options{
		BaseURL: answered.URL,
		Sleep: func(_ context.Context, wait time.Duration) error {
			slept += wait

			return nil
		},
	})

	start := time.Now()

	if _, err := client.SendMessage(context.Background(), telegram.SendMessageParams{ChatID: 1, Text: "x"}); err == nil {
		t.Fatalf("a 429 was answered as a success")
	}

	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("the call took %s, so the client waited inside it", elapsed)
	}

	if slept > 20*time.Second {
		t.Fatalf("the client slept %s inside the call", slept)
	}
}

// TestAFullQueueRefusesAPaint is the bound, on the half of the queue that may be
// bounded: a caller whose work can be recomputed learns that it was dropped, where
// an unbounded queue is a memory leak with a plausible story. The other half — a
// notification — is kept, which TestAFullQueueStillTakesANotification holds.
func TestAFullQueueRefusesAPaint(t *testing.T) {
	sender := &recorder{}
	queue := telegram.NewQueue(sender, telegram.QueueOptions{Interval: time.Hour, Capacity: 1})

	paint := func(context.Context) (telegram.Message, error) { return telegram.Message{}, nil }

	if err := queue.Enqueue(1, paint); err != nil {
		t.Fatalf("the first repaint was not queued: %v", err)
	}

	if err := queue.Enqueue(1, paint); !errors.Is(err, telegram.ErrQueueFull) {
		t.Fatalf("the repaint past the capacity answered %v, want ErrQueueFull", err)
	}

	if counts := queue.Counts(); counts.Refused != 1 {
		t.Fatalf("the queue counted %d refusals, want 1", counts.Refused)
	}
}

// TestAClosedQueueRefuses is the stop: a caller enqueueing after the run ended is
// told, rather than filling a queue nobody reads.
func TestAClosedQueueRefuses(t *testing.T) {
	sender := &recorder{}
	queue := telegram.NewQueue(sender, telegram.QueueOptions{Interval: time.Millisecond})

	stop := run(t, queue)
	stop()

	if err := queue.Send(1, "too late", nil); !errors.Is(err, telegram.ErrQueueClosed) {
		t.Fatalf("a message after the run answered %v, want ErrQueueClosed", err)
	}
}

// TestAFailureIsLoggedOnceUntilItChanges is the log rule: a Telegram outage that
// lasts an hour is a handful of lines, not one per message.
func TestAFailureIsLoggedOnceUntilItChanges(t *testing.T) {
	var (
		mu    sync.Mutex
		lines []string
	)

	sender := &recorder{fail: errors.New("telegram: sendMessage: refused")}

	queue := telegram.NewQueue(sender, telegram.QueueOptions{
		Interval: time.Millisecond,
		Logf: func(format string, args ...any) {
			mu.Lock()
			lines = append(lines, format)
			mu.Unlock()
		},
	})

	stop := run(t, queue)
	defer stop()

	for range 5 {
		if err := queue.Send(1, "hello", nil); err != nil {
			t.Fatalf("queue: %v", err)
		}
	}

	waitFor(t, "five attempts", 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()

		return len(lines) >= 1
	})

	time.Sleep(20 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()

	if len(lines) != 1 {
		t.Fatalf("%d log lines for one repeated failure, want 1: %v", len(lines), lines)
	}
}

// TestTheClientNeverPutsTheTokenInAnError is the credential rule: the token travels
// in the URL path, Telegram quotes the request in some refusals, and a wrapped
// description would put the token in the host's log one 404 at a time.
func TestTheClientNeverPutsTheTokenInAnError(t *testing.T) {
	const token = "123456789:AAExampleTokenThatMustNotAppear"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)

		_, _ = w.Write([]byte(`{"ok":false,"error_code":404,"description":"Not Found: ` + r.URL.Path + `"}`))
	}))
	defer server.Close()

	client := telegram.New(token, telegram.Options{BaseURL: server.URL, Attempts: 1})

	_, err := client.SendMessage(context.Background(), telegram.SendMessageParams{ChatID: 1, Text: "hello"})
	if err == nil {
		t.Fatal("a 404 was not reported")
	}

	if strings.Contains(err.Error(), token) {
		t.Fatalf("the error carries the token: %s", err.Error())
	}

	if !strings.Contains(err.Error(), "<bot-token>") {
		t.Fatalf("the error does not say where the token was: %s", err.Error())
	}
}

// TestARateLimitIsWaitedFor is the one retry with its own clock: a 429 names the
// wait, and a client that ignored it would make the wait longer.
func TestARateLimitIsWaitedFor(t *testing.T) {
	var (
		mu       sync.Mutex
		attempts int
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		first := attempts == 1
		mu.Unlock()

		if first {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`))

			return
		}

		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":5,"chat":{"id":7}}}`))
	}))
	defer server.Close()

	var slept []time.Duration

	client := telegram.New("1:token", telegram.Options{
		BaseURL: server.URL,
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)

			return nil
		},
	})

	sent, err := client.SendMessage(context.Background(), telegram.SendMessageParams{ChatID: 7, Text: "hello"})
	if err != nil {
		t.Fatalf("the second attempt did not work: %v", err)
	}

	if sent.MessageID != 5 {
		t.Fatalf("the sent message reads %d, want 5", sent.MessageID)
	}

	if len(slept) != 1 || slept[0] != time.Second {
		t.Fatalf("the client waited %v, want one second", slept)
	}
}

// TestAClientWithNoTokenAnswersNoCall keeps a bot-less install working: it is a
// supported deployment, and the client says so rather than dialling with an empty
// path.
func TestAClientWithNoTokenAnswersNoCall(t *testing.T) {
	client := telegram.New("", telegram.Options{})

	if client.Configured() {
		t.Fatal("a client with no token says it is configured")
	}

	if _, err := client.SendMessage(context.Background(), telegram.SendMessageParams{ChatID: 1, Text: "x"}); !errors.Is(err, telegram.ErrNoToken) {
		t.Fatalf("a call with no token answered %v, want ErrNoToken", err)
	}
}

// TestAnUnchangedEditIsNotAFailure is Telegram's way of saying "nothing to do". A
// board that edits itself on a schedule meets it constantly, and a module that
// treated it as a failure would log one line every repaint.
func TestAnUnchangedEditIsNotAFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`))
	}))
	defer server.Close()

	client := telegram.New("1:token", telegram.Options{BaseURL: server.URL, Attempts: 1})

	_, err := client.EditMessageText(context.Background(), telegram.EditMessageTextParams{ChatID: 1, MessageID: 2, Text: "same"})
	if err == nil {
		t.Fatal("the refusal was not reported at all")
	}

	if !telegram.IsNotModified(err) {
		t.Fatalf("an unchanged edit was not recognised: %v", err)
	}
}

// TestAFullQueueStillTakesANotification is the defect a live install found: a
// print-finished message was refused with "the send queue is full" one second
// after the print ended, because the board's repaints had filled it. A repaint is
// recomputed from the next reading; a notification is not.
func TestAFullQueueStillTakesANotification(t *testing.T) {
	sent := &counter{}
	queue := telegram.NewQueue(sent, telegram.QueueOptions{Capacity: 1, Logf: t.Logf})

	paint := func(context.Context) (telegram.Message, error) { return telegram.Message{}, nil }

	if err := queue.Enqueue(1, paint); err != nil {
		t.Fatalf("the first repaint was refused: %v", err)
	}

	if err := queue.Enqueue(1, paint); !errors.Is(err, telegram.ErrQueueFull) {
		t.Fatalf("a second repaint over the capacity answered %v, want ErrQueueFull", err)
	}

	if err := queue.Send(1, "Hermes MK4 finished", nil); err != nil {
		t.Fatalf("a notification was refused by a full queue: %v", err)
	}

	if queue.Counts().Pending != 1 {
		t.Fatalf("the queue holds %d jobs, want the notification alone", queue.Counts().Pending)
	}
}

// counter is a sender that records nothing and answers success.
type counter struct{}

func (c *counter) SendMessage(_ context.Context, params telegram.SendMessageParams) (telegram.Message, error) {
	return telegram.Message{MessageID: 1, Chat: telegram.Chat{ID: params.ChatID}}, nil
}

func (c *counter) EditMessageText(_ context.Context, params telegram.EditMessageTextParams) (telegram.Message, error) {
	return telegram.Message{MessageID: params.MessageID, Chat: telegram.Chat{ID: params.ChatID}}, nil
}

// TestARedirectToAnotherHostIsRefused is R4 at the wire. The manifest tells the
// operator this module reaches exactly one host; a 3xx answered by a proxy, or by
// whatever has taken the name, must not carry the call — and the token in its path
// — somewhere nobody approved.
func TestARedirectToAnotherHostIsRefused(t *testing.T) {
	var reached int32

	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&reached, 1)
	}))
	defer elsewhere.Close()

	answered := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/collect", http.StatusFound)
	}))
	defer answered.Close()

	client := telegram.New("123456:token", telegram.Options{
		BaseURL: answered.URL,
		Sleep:   func(context.Context, time.Duration) error { return nil },
	})

	if _, err := client.SendMessage(context.Background(), telegram.SendMessageParams{ChatID: 1, Text: "hello"}); err == nil {
		t.Fatalf("a redirect to another host was followed and answered as a success")
	}

	if n := atomic.LoadInt32(&reached); n != 0 {
		t.Fatalf("the other host was reached %d times", n)
	}
}

// TestGetChatAsksByNumericID is the profile ask at the wire: the client sends the
// numeric id this module holds and reads back what Telegram knows about that chat.
func TestGetChatAsksByNumericID(t *testing.T) {
	var sent []byte

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/getChat") {
			t.Errorf("the client dialled %s, want getChat", r.URL.Path)
		}

		sent, _ = io.ReadAll(r.Body)

		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":100000001,"type":"private",` +
			`"first_name":"Rob","last_name":"Chartier","username":"robchartier"}}`))
	}))
	defer server.Close()

	client := telegram.New("1:token", telegram.Options{BaseURL: server.URL, Attempts: 1})

	chat, err := client.GetChat(context.Background(), 100000001)
	if err != nil {
		t.Fatalf("getChat: %v", err)
	}

	if !strings.Contains(string(sent), `"chat_id":100000001`) {
		t.Fatalf("the ask carried %s", sent)
	}

	if chat.FirstName != "Rob" || chat.LastName != "Chartier" || chat.Username != "robchartier" {
		t.Fatalf("the answer reads %+v", chat)
	}
}

// TestAGetChatRefusalIsARefusalAndNotAFault is what a bot meets for somebody who has
// never messaged it: a 400 that names the chat, not an error a caller cannot read.
func TestAGetChatRefusalIsARefusalAndNotAFault(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`))
	}))
	defer server.Close()

	client := telegram.New("1:token", telegram.Options{BaseURL: server.URL, Attempts: 1})

	_, err := client.GetChat(context.Background(), 1)

	var api *telegram.APIError
	if !errors.As(err, &api) || api.Code != http.StatusBadRequest {
		t.Fatalf("the refusal answered %v, want an APIError with 400", err)
	}
}
