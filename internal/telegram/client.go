// Package telegram is an outbound-only client for the Telegram Bot API.
//
// It speaks HTTPS to one host, api.telegram.org, and that is the whole of its
// network surface: the module runs no webhook and listens on no port. Commands
// arrive because the module asks for them, with getUpdates and a long poll — an
// empty request the server holds open for up to a minute — which is the shape a
// process behind a home router can have and a webhook is not.
//
// # The token
//
// The token is a credential that travels in the URL path of every call. It is
// carried here, never logged, never written to the module's own store, and
// scrubbed out of every error this package returns: Telegram answers some
// refusals with a description that quotes the request, and a client that wrapped
// that description unchanged would put the token in the host's log one 404 at a
// time. TestNoErrorCarriesTheToken holds that.
//
// # Retries
//
// A send is retried on a transport error, on a 5xx, and on a 429 after the wait
// the server itself names. Everything else is a 4xx that will fail again
// unchanged, and it is returned rather than repeated: retrying a "chat not
// found" costs three calls and tells nobody anything.
//
// # What this package does not do
//
// It holds no queue and no rate limit — see queue.go, which is what a caller uses
// so that one chat cannot starve another — and it makes no decision about what to
// say.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultBaseURL is the one host this module connects to, and the manifest
// declares it in egress. TestTheDeclaredEgressIsTheOneTheClientDials holds the
// two together.
const DefaultBaseURL = "https://api.telegram.org"

// The bounds on one call.
const (
	// sendTimeout bounds one send, edit or answer. The host's own deadline on a
	// call into this module is 10 s, and a send is never on that path — it is
	// made by the queue's own goroutine — but a call that hangs for a minute
	// holds a queue slot for a minute.
	sendTimeout = 15 * time.Second

	// pollGrace is added to the long poll's own timeout, which is how long the
	// server may hold the request before answering it with nothing.
	pollGrace = 10 * time.Second

	// maxResponse bounds one answer. Telegram's own answers are small; a proxy
	// that answers an HTML error page is caught here rather than parsed.
	maxResponse = 1 << 20

	// redacted is what a token becomes in an error line.
	redacted = "<bot-token>"
)

// The errors this package reports about itself.
var (
	// ErrNoToken reports a client built with no token, which a caller should
	// have refused before it built one.
	ErrNoToken = errors.New("telegram: the client has no bot token")

	// ErrTextTooLong reports text over MaxText. Telegram answers 400 for it and
	// names no length, so it is caught here instead.
	ErrTextTooLong = fmt.Errorf("telegram: the text is longer than %d characters", MaxText)
)

// APIError is one refusal from Telegram itself: an error_code and a description.
type APIError struct {
	// Method is the call that was refused.
	Method string
	// Code is Telegram's error_code, or the HTTP status when the answer carried
	// no envelope.
	Code int
	// Description is Telegram's own sentence. It may quote the request, so it is
	// redacted by the caller that wraps it.
	Description string
	// RetryAfter is the wait a 429 asks for, in seconds, and zero otherwise.
	RetryAfter int
}

// Error renders one refusal.
func (e *APIError) Error() string {
	return fmt.Sprintf("%s answered %d: %s", e.Method, e.Code, e.Description)
}

// Retryable reports whether the same call can succeed unchanged later.
func (e *APIError) Retryable() bool { return e.Code == http.StatusTooManyRequests || e.Code >= 500 }

// IsNotModified reports whether an edit was refused because the text is already
// what was asked for. It is Telegram's way of saying "nothing to do", and a board
// that edits itself on a schedule meets it constantly.
func IsNotModified(err error) bool {
	var api *APIError
	if !errors.As(err, &api) {
		return false
	}

	return api.Code == http.StatusBadRequest && strings.Contains(api.Description, "message is not modified")
}

// IsEditImpossible reports whether an edit can never succeed for that message.
//
// Telegram answers 400 "message to edit not found" for one that was deleted, and
// 400 "message can't be edited" for one it will not let a bot rewrite. Those are
// the only answers that justify posting a fresh message in its place.
//
// Everything else — a timeout, a 429, a 500 — is a failure to try again later, and
// it is deliberately NOT in this list. A live install showed what treating it as
// terminal costs: two minutes of Telegram timing out became three duplicated board
// messages in the operator's chat, each one a full copy of a card he was reading.
func IsEditImpossible(err error) bool {
	var api *APIError
	if !errors.As(err, &api) {
		return false
	}

	if api.Code != http.StatusBadRequest {
		return false
	}

	return strings.Contains(api.Description, "message to edit not found") ||
		strings.Contains(api.Description, "message can't be edited")
}

// callError is one failure of one call, with the token scrubbed out of the text
// and the cause kept for errors.As. Without it a caller could not tell a 429 from
// a 400, and the token could reach a log line through a description.
type callError struct {
	method string
	text   string
	cause  error
}

// Error renders the scrubbed text.
func (e *callError) Error() string { return "telegram: " + e.method + ": " + e.text }

// Unwrap returns what went wrong, so errors.As finds an *APIError.
func (e *callError) Unwrap() error { return e.cause }

// Options is how a client is built. Every field has a default, so the zero value
// is the production client.
type Options struct {
	// BaseURL replaces https://api.telegram.org. It exists for a test's
	// httptest server and for nothing else.
	BaseURL string
	// HTTP is the transport. Nil takes a client with no overall timeout, because
	// a long poll's deadline is the request's own.
	HTTP *http.Client
	// Now is the clock. Nil takes time.Now.
	Now func() time.Time
	// Sleep waits, and returns early when the context ends. Nil takes a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Attempts is how many times one call is tried. Zero takes 3.
	Attempts int
}

// Client speaks the Bot API to one bot.
type Client struct {
	token string
	base  string
	// host is the host the base URL names, kept so every call can be held to it.
	host     string
	http     *http.Client
	now      func() time.Time
	sleep    func(ctx context.Context, d time.Duration) error
	attempts int
}

// New builds a client. An empty token is not refused here — a module with no
// token is a supported install — but every call answers ErrNoToken.
func New(token string, options Options) *Client {
	if options.BaseURL == "" {
		options.BaseURL = DefaultBaseURL
	}

	if options.HTTP == nil {
		// No overall timeout: a long poll is held open by the server for as long
		// as its own `timeout` says, and the per-call context is the deadline
		// that matters.
		options.HTTP = &http.Client{
			Timeout: 0,
			// A redirect is not a road out of the declared space. The manifest tells
			// the operator this module connects to api.telegram.org and nowhere else,
			// and the platform does not enforce that; this does. A 3xx answered by a
			// proxy, or by anything that has taken the name, must not be followed to
			// a host nobody approved.
			CheckRedirect: func(request *http.Request, via []*http.Request) error {
				return fmt.Errorf("%w: a redirect to %s was refused", errOutsideDeclaredSpace, request.URL.Host)
			},
		}
	}

	if options.Now == nil {
		options.Now = time.Now
	}

	if options.Sleep == nil {
		options.Sleep = sleepContext
	}

	if options.Attempts <= 0 {
		options.Attempts = 3
	}

	return &Client{
		token:    strings.TrimSpace(token),
		base:     strings.TrimSuffix(options.BaseURL, "/"),
		host:     hostOf(options.BaseURL),
		http:     options.HTTP,
		now:      options.Now,
		sleep:    options.Sleep,
		attempts: options.Attempts,
	}
}

// Configured reports whether a token is set.
func (c *Client) Configured() bool { return c.token != "" }

// redact scrubs the token out of one line.
//
// The literal token is only one of the shapes it arrives in. A token pasted with a quote, an angle
// bracket or a stray percent sign is escaped by the URL machinery before it reaches an error, so
// replacing the exact string misses it — and that is how a token reached the status route's
// last_error and the log. Both the escaped forms and the path segment it always travels in are
// removed here, so any line this package produces can be pasted into a bug report as it stands.
func (c *Client) redact(text string) string {
	if c.token == "" {
		return text
	}

	for _, held := range []string{c.token, url.PathEscape(c.token), url.QueryEscape(c.token)} {
		if held != "" {
			text = strings.ReplaceAll(text, held, redacted)
		}
	}

	return maskBotPath(text)
}

// maskBotPath replaces whatever follows "/bot" up to the next separator. A token that none of the
// exact replacements above matched still travels in that one segment of a Telegram address, and a
// segment is enough to leak it.
func maskBotPath(text string) string {
	const marker = "/bot"

	var out strings.Builder

	for {
		at := strings.Index(text, marker)
		if at < 0 {
			out.WriteString(text)

			return out.String()
		}

		out.WriteString(text[:at+len(marker)])
		rest := text[at+len(marker):]

		end := strings.IndexAny(rest, "/\"' 	\r\n?&")
		if end < 0 {
			out.WriteString(redacted)

			return out.String()
		}

		out.WriteString(redacted)
		text = rest[end:]
	}
}

// GetUpdates asks for everything that happened after params.Offset.
//
// A call with no updates waits in the server for params.Timeout seconds and then
// answers an empty list, which is what makes this a long poll rather than a
// request a second.
func (c *Client) GetUpdates(ctx context.Context, params GetUpdatesParams) ([]Update, error) {
	deadline := time.Duration(params.Timeout)*time.Second + pollGrace

	var updates []Update

	err := c.callWithin(ctx, "getUpdates", deadline, params, &updates)
	if err != nil {
		return nil, err
	}

	return updates, nil
}

// SendMessage posts one message and answers what the server made of it, which
// carries the message id a board needs.
func (c *Client) SendMessage(ctx context.Context, params SendMessageParams) (Message, error) {
	if len(params.Text) > MaxText {
		return Message{}, ErrTextTooLong
	}

	var sent Message

	err := c.callWithin(ctx, "sendMessage", sendTimeout, params, &sent)

	return sent, err
}

// EditMessageText replaces the text of a message this bot sent.
func (c *Client) EditMessageText(ctx context.Context, params EditMessageTextParams) (Message, error) {
	if len(params.Text) > MaxText {
		return Message{}, ErrTextTooLong
	}

	var sent Message

	err := c.callWithin(ctx, "editMessageText", sendTimeout, params, &sent)

	return sent, err
}

// DeleteMessage removes one message this module posted. It is used for one thing:
// taking an answer out of a chat that a person no longer needs to read.
func (c *Client) DeleteMessage(ctx context.Context, chatID, messageID int64) error {
	params := struct {
		ChatID    int64 `json:"chat_id"`
		MessageID int64 `json:"message_id"`
	}{ChatID: chatID, MessageID: messageID}

	return c.callWithin(ctx, "deleteMessage", sendTimeout, params, nil)
}

func (c *Client) ClearButtons(ctx context.Context, chatID, messageID int64) error {
	params := struct {
		ChatID      int64                `json:"chat_id"`
		MessageID   int64                `json:"message_id"`
		ReplyMarkup InlineKeyboardMarkup `json:"reply_markup"`
	}{
		ChatID:      chatID,
		MessageID:   messageID,
		ReplyMarkup: InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{}},
	}

	return c.callWithin(ctx, "editMessageReplyMarkup", sendTimeout, params, nil)
}

// PinMessage holds one message at the top of its chat.
//
// It is how each printer's card stays where a person can see it: a chat with six
// printers holds six pinned messages, and the one being watched is one swipe from the
// top instead of a day up the history. Telegram refuses the call when the bot may not
// manage pinned messages in that chat, and when the chat already holds as many as it
// allows; both come back as an APIError and the caller logs one line and carries on,
// because a card that is not pinned is still a card.
func (c *Client) PinMessage(ctx context.Context, chatID, messageID int64) error {
	params := struct {
		ChatID    int64 `json:"chat_id"`
		MessageID int64 `json:"message_id"`
		// Silent, because a pin is not news: Telegram would otherwise buzz the chat
		// for a card that was posted and pinned in the same second.
		DisableNotification bool `json:"disable_notification"`
	}{ChatID: chatID, MessageID: messageID, DisableNotification: true}

	return c.callWithin(ctx, "pinChatMessage", sendTimeout, params, nil)
}

// AnswerCallbackQuery clears the pending mark a button press leaves on a client.
func (c *Client) AnswerCallbackQuery(ctx context.Context, params AnswerCallbackQueryParams) error {
	return c.callWithin(ctx, "answerCallbackQuery", sendTimeout, params, nil)
}

// SetMyCommands publishes the menu Telegram shows when somebody types a slash.
func (c *Client) SetMyCommands(ctx context.Context, commands []BotCommand) error {
	return c.callWithin(ctx, "setMyCommands", sendTimeout, map[string]any{"commands": commands}, nil)
}

// GetChat asks what Telegram knows about one chat, by the numeric id this module
// holds. A bot may only ask about somebody who has talked to it, so a refusal here
// is an ordinary answer ("chat not found") rather than a fault of the module's: the
// caller is internal/bot/profile.go, which says so once and stops asking.
func (c *Client) GetChat(ctx context.Context, chatID int64) (Chat, error) {
	var chat Chat

	err := c.callWithin(ctx, "getChat", sendTimeout, map[string]any{"chat_id": chatID}, &chat)

	return chat, err
}

// callWithin runs one call under a deadline of its own.
func (c *Client) callWithin(ctx context.Context, method string, limit time.Duration, params, into any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	return c.call(ctx, method, params, into)
}

// call posts one method and reads one envelope, retrying what can be retried.
func (c *Client) call(ctx context.Context, method string, params, into any) error {
	if c.token == "" {
		return ErrNoToken
	}

	body, err := json.Marshal(params)
	if err != nil {
		return &callError{method: method, text: "encode the params", cause: err}
	}

	url := c.base + "/bot" + c.token + "/" + method

	var last error

	for attempt := 1; ; attempt++ {
		err = c.once(ctx, url, method, body, into)
		if err == nil {
			return nil
		}

		last = err

		if attempt >= c.attempts || !retryable(err) || ctx.Err() != nil {
			return err
		}

		wait := backoff(attempt)

		// A 429 that asks for longer than one call should hold is not slept on: the
		// caller holds the queue instead, so a long ban delays sending rather than
		// freezing the one goroutine that sends everything.
		const maxInlineWait = 20 * time.Second

		var api *APIError
		if errors.As(err, &api) && api.RetryAfter > 0 {
			wait = time.Duration(api.RetryAfter) * time.Second

			if wait > maxInlineWait {
				return err
			}
		}

		if err = c.sleep(ctx, wait); err != nil {
			return last
		}
	}
}

// errOutsideDeclaredSpace is a call to a host the manifest does not declare.
var errOutsideDeclaredSpace = errors.New("telegram: the address is outside the host this module declares")

// hostOf reads the host out of the base URL.
func hostOf(base string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return ""
	}

	return parsed.Host
}

// checkDeclared refuses any address whose host is not the one the base URL names.
//
// Every URL this client builds comes from the base, so a mismatch here means
// something rewrote it — a redirect that slipped through, a caller that passed a
// whole URL where a method name belonged. The answer is a refusal, not a dial: the
// egress entry is a promise to the operator about what this process reaches.
func (c *Client) checkDeclared(address string) error {
	parsed, err := url.Parse(address)
	if err != nil {
		// url.Parse's error prints the address it could not read, and the address carries the token.
		// It is scrubbed here rather than only where this is called, so the refusal is safe on its own.
		return fmt.Errorf("telegram: the address is not a URL: %s", c.redact(err.Error()))
	}

	if c.host == "" || parsed.Host != c.host {
		return fmt.Errorf("%w: %s", errOutsideDeclaredSpace, parsed.Host)
	}

	return nil
}

// once makes one request.
func (c *Client) once(ctx context.Context, url, method string, body []byte, into any) error {
	if err := c.checkDeclared(url); err != nil {
		// This error names the address, and the address carries the token. It was the one path
		// that returned the text as it came.
		return &callError{method: method, text: c.redact(err.Error()), cause: err}
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return &callError{method: method, text: "build the request", cause: err}
	}

	request.Header.Set("Content-Type", "application/json")

	answer, err := c.http.Do(request)
	if err != nil {
		// The transport's error quotes the URL, which carries the token.
		return &callError{method: method, text: c.redact(err.Error()), cause: err}
	}

	defer func() { _ = answer.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(answer.Body, maxResponse))
	if err != nil {
		return &callError{method: method, text: "read the answer", cause: err}
	}

	var envelope struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}

	if err = json.Unmarshal(raw, &envelope); err != nil {
		return &callError{method: method, text: fmt.Sprintf("answered %d and the body is not JSON: %s",
			answer.StatusCode, c.redact(clip(raw))), cause: err}
	}

	if !envelope.OK {
		code := envelope.ErrorCode
		if code == 0 {
			code = answer.StatusCode
		}

		api := &APIError{
			Method:      method,
			Code:        code,
			Description: c.redact(envelope.Description),
			RetryAfter:  envelope.Parameters.RetryAfter,
		}

		return &callError{method: method, text: api.Error(), cause: api}
	}

	if into == nil || len(envelope.Result) == 0 {
		return nil
	}

	if err = json.Unmarshal(envelope.Result, into); err != nil {
		return &callError{method: method, text: "read the result", cause: err}
	}

	return nil
}

// retryable reports whether a failure can succeed unchanged later.
func retryable(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.Retryable()
	}

	// A transport failure is worth one more try: a refused connection, a reset,
	// a DNS answer that took too long. A context that ended is caught before this
	// is asked.
	return true
}

// backoff is the wait before attempt n+1: one second, two, four, and half a
// minute at most.
func backoff(attempt int) time.Duration {
	wait := time.Second << (attempt - 1)
	if wait > 30*time.Second || wait <= 0 {
		wait = 30 * time.Second
	}

	return wait
}

// sleepContext waits, and returns early when the context ends.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// clip cuts a body to something an error line can carry.
func clip(raw []byte) string {
	const limit = 200

	text := strings.TrimSpace(string(raw))
	if len(text) <= limit {
		return text
	}

	return text[:limit] + "..."
}
