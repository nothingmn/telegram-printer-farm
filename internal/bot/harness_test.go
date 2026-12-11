package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// ---- fakes ---------------------------------------------------------------

// syncQueue runs a job as it is enqueued. Every screen a handler paints is
// therefore on the message and in the store by the time the handler returns, which
// is what makes an assertion about a screen an assertion about one call.
type syncQueue struct {
	mu   sync.Mutex
	err  error
	jobs int
}

// EnqueueCoalesced runs the job at once, exactly as Enqueue does: this queue holds no
// backlog to coalesce into, so a test sees the effect immediately.
func (q *syncQueue) EnqueueCoalesced(chatID int64, _ string, job telegram.Job) error {
	return q.Enqueue(chatID, job)
}

func (q *syncQueue) Enqueue(_ int64, job telegram.Job) error {
	if q.err != nil {
		return q.err
	}

	q.mu.Lock()
	q.jobs++
	q.mu.Unlock()

	_, err := job(context.Background())

	return err
}

// sender records every call the bot makes to Telegram.
type sender struct {
	mu      sync.Mutex
	sent    []telegram.SendMessageParams
	edits   []telegram.EditMessageTextParams
	answers []telegram.AnswerCallbackQueryParams
	posted  []int64
	deleted []int64
	cleared []int64
	pinned  []int64

	// deleteFail is what DeleteMessage answers when a test needs the removal to fail,
	// which is what Telegram does for a message older than 48 hours.
	deleteFail error
	// pinFail is what PinMessage answers when a test needs the pin refused, which is
	// what Telegram does in a chat where the bot may not manage pinned messages.
	pinFail error
	// deleteHook runs inside DeleteMessage, before it answers.
	deleteHook func()
	next       int64
	fail       error
	// editFail is what EditMessageText answers when a test needs an edit to fail.
	editFail error
}

func (s *sender) SendMessage(_ context.Context, params telegram.SendMessageParams) (telegram.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.fail != nil {
		return telegram.Message{}, s.fail
	}

	s.next++
	s.sent = append(s.sent, params)
	s.posted = append(s.posted, s.next)

	return telegram.Message{MessageID: s.next, Chat: telegram.Chat{ID: params.ChatID}}, nil
}

func (s *sender) EditMessageText(_ context.Context, params telegram.EditMessageTextParams) (telegram.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.edits = append(s.edits, params)

	if s.editFail != nil {
		return telegram.Message{}, s.editFail
	}

	return telegram.Message{MessageID: params.MessageID, Chat: telegram.Chat{ID: params.ChatID}}, nil
}

func (s *sender) DeleteMessage(_ context.Context, chatID, messageID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// deleteHook runs inside the call, which is how a test asks what the module had
	// recorded at the moment it decided to remove the old screen.
	if s.deleteHook != nil {
		s.deleteHook()
	}

	if s.deleteFail != nil {
		return s.deleteFail
	}

	s.deleted = append(s.deleted, messageID)

	return nil
}

func (s *sender) ClearButtons(_ context.Context, chatID, messageID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.cleared = append(s.cleared, messageID)

	return nil
}

// PinMessage records the pins a paint attempted. A refusal is the one answer this
// module tolerates: the message stays, and a card that is not pinned is still a card.
func (s *sender) PinMessage(_ context.Context, chatID, messageID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.pinFail != nil {
		return s.pinFail
	}

	s.pinned = append(s.pinned, messageID)

	return nil
}

func (s *sender) AnswerCallbackQuery(_ context.Context, params telegram.AnswerCallbackQueryParams) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.answers = append(s.answers, params)

	return nil
}

func (s *sender) texts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]string, 0, len(s.sent)+len(s.edits))

	for _, held := range s.sent {
		out = append(out, held.Text)
	}

	for _, held := range s.edits {
		out = append(out, held.Text)
	}

	return out
}

// textsTo is every message sent into one chat, which is how a test tells the
// admins' approval prompt apart from the answer a stranger got.
func (s *sender) textsTo(chatID int64) []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]string, 0, len(s.sent))

	for _, held := range s.sent {
		if held.ChatID == chatID {
			out = append(out, held.Text)
		}
	}

	return out
}

func (s *sender) answered() []telegram.AnswerCallbackQueryParams {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]telegram.AnswerCallbackQueryParams(nil), s.answers...)
}

// later is a record a printer answers with once it has been read reads times:
// how a test plays a machine that acknowledges a verb a moment after it arrived,
// which is the shape of the defect the wait in actions.go exists for.
type later struct {
	reads  int
	device deviceapi.Device
}

// farm is the printers a handler sees, with every call recorded.
type farm struct {
	snapshots    []printer.Snapshot
	records      map[string]deviceapi.Device
	acknowledges map[string]later
	jobs         map[string]deviceapi.Jobs
	history      []deviceapi.Job

	commandResult deviceapi.Result
	commandErr    error

	mu       sync.Mutex
	commands []string
	argued   []command
	reads    int
	readFor  map[string]int
}

// command is one verb with the arguments it carried. A dialog action is the only
// verb in this build that has any, and the two it carries are what a test reads.
type command struct {
	id   string
	verb string
	args map[string]string
}

func (f *farm) Snapshots() []printer.Snapshot { return f.snapshots }

func (f *farm) Record(_ context.Context, id string) (deviceapi.Device, error) {
	f.mu.Lock()
	f.reads++
	if f.readFor == nil {
		f.readFor = map[string]int{}
	}
	f.readFor[id]++
	reads := f.readFor[id]
	later, replaced := f.acknowledges[id]
	f.mu.Unlock()

	device, known := f.records[id]
	if !known {
		return deviceapi.Device{}, context.Canceled
	}

	if replaced && reads > later.reads {
		return later.device, nil
	}

	return device, nil
}

// readsOf is how many times one printer's record has been read, which is how a test
// says the wait settled on the read that moved rather than carrying on.
func (f *farm) readsOf(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.readFor[id]
}

// readCount is how many records this farm has answered, which is how a test says
// that a call made no host read at all.
func (f *farm) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.reads
}

func (f *farm) Jobs(_ context.Context, id string) (deviceapi.Jobs, error) {
	return f.jobs[id], nil
}

func (f *farm) History(_ context.Context, limit int) ([]deviceapi.Job, error) {
	if limit > len(f.history) {
		limit = len(f.history)
	}

	return f.history[:limit], nil
}

func (f *farm) Command(_ context.Context, id, verb string) (deviceapi.Result, error) {
	f.mu.Lock()
	f.commands = append(f.commands, id+" "+verb)
	f.mu.Unlock()

	return f.commandResult, f.commandErr
}

func (f *farm) CommandWith(_ context.Context, id, verb string, args map[string]string) (deviceapi.Result, error) {
	f.mu.Lock()
	f.commands = append(f.commands, id+" "+verb)
	f.argued = append(f.argued, command{id: id, verb: verb, args: args})
	f.mu.Unlock()

	return f.commandResult, f.commandErr
}

func (f *farm) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.commands...)
}

// withArguments is every command that carried any, in the order they were sent.
func (f *farm) withArguments() []command {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]command(nil), f.argued...)
}

// ---- builders -------------------------------------------------------------

// deviceRecord is one printer's live record: the state word, the driver the guard
// table is keyed by, and the verbs the printer itself declares.
func deviceRecord(id, state string, capabilities ...string) deviceapi.Device {
	word, err := json.Marshal(state)
	if err != nil {
		panic(err)
	}

	return deviceapi.Device{
		ID:           id,
		Name:         "Hermes MK4",
		Driver:       "xbuddy",
		Connected:    true,
		Capabilities: capabilities,
		State:        map[string]json.RawMessage{printer.PathState: word},
	}
}

// snapshotOf is one printer's reading, as the board and the card draw it.
func snapshotOf(id, state string, connected bool) printer.Snapshot {
	return printer.Snapshot{
		ID:        id,
		Name:      "Hermes MK4",
		Connected: connected,
		State:     printer.Reading[string]{Value: state, Known: true},
		Job: printer.Job{
			Live:     connected,
			Running:  printer.Reading[bool]{Value: true, Known: true},
			Progress: printer.Reading[float64]{Value: 47, Known: true},
			Remaining: printer.Reading[time.Duration]{
				Value: 72 * time.Minute,
				Known: true,
			},
			Display: printer.Reading[string]{Value: "milk-crate", Known: true},
		},
		Material:   printer.Reading[string]{Value: "PETG", Known: true},
		LastChange: time.Now().Add(-2 * time.Second),
		Age:        2 * time.Second,
	}
}

// access is the host's access.check as this bot asks it: about the module itself,
// and about nobody else. A subject named in the question is a question the host
// refuses, so the fake refuses it too — a test cannot pass by asking about
// somebody else.
type access struct {
	mu     sync.Mutex
	allow  bool
	err    error
	asked  []accessapi.CheckParams
	answer int
}

func (a *access) Check(_ context.Context, params accessapi.CheckParams) (accessapi.Decision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if params.Subject != "" {
		return accessapi.Decision{}, fmt.Errorf("%w: this operation decides about the caller and "+
			"about nobody else", accessapi.ErrInvalidQuestion)
	}

	a.asked = append(a.asked, params)
	a.answer++

	if a.err != nil {
		return accessapi.Decision{}, a.err
	}

	return accessapi.Decision{Allowed: a.allow}, nil
}

// grant changes the answer the host gives, which is an administrator writing the
// grant or taking it back.
func (a *access) grant(allow bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.allow = allow
}

// questions is every question this fake was asked.
func (a *access) questions() []accessapi.CheckParams {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]accessapi.CheckParams(nil), a.asked...)
}

// clock is a clock a test moves by hand, so an answer with a minute's life is
// aged without waiting a minute.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.at
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.at = c.at.Add(d)
}

// lines is what the bot wrote to the host's log, kept so a test can count what it
// said. It is still printed, because a failing test is easier to read with it.
type lines struct {
	mu   sync.Mutex
	out  func(format string, args ...any)
	held []string
}

func (l *lines) logf(format string, args ...any) {
	text := fmt.Sprintf(format, args...)

	l.mu.Lock()
	l.held = append(l.held, text)
	l.mu.Unlock()

	if l.out != nil {
		l.out("%s", text)
	}
}

func (l *lines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.held...)
}

// count is how many lines contain one phrase.
func (l *lines) count(phrase string) int {
	found := 0

	for _, held := range l.all() {
		if strings.Contains(held, phrase) {
			found++
		}
	}

	return found
}

// harness is one chat with everything behind it.
type harness struct {
	chat    *Chat
	sender  *sender
	farm    *farm
	store   *store.Store
	now     time.Time
	clock   *clock
	access  *access
	control *Control
	logs    *lines
}

// newHarness builds a chat whose store is a real file in a temporary directory and
// whose Telegram calls are recorded rather than made.
func newHarness(t *testing.T) *harness {
	t.Helper()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	guard, err := LoadGuard()
	if err != nil {
		t.Fatalf("load the guard: %v", err)
	}

	held := &farm{
		records:       map[string]deviceapi.Device{},
		acknowledges:  map[string]later{},
		jobs:          map[string]deviceapi.Jobs{},
		commandResult: deviceapi.Result{OK: true},
	}

	recorder := &sender{}
	queue := &syncQueue{}

	now := time.Date(2026, 11, 27, 12, 4, 0, 0, time.UTC)

	// One clock for everything: the board's, the handlers' and the notifier's. A test
	// that advances it to see a line expire must not have the board judging that line
	// against the wall clock of the machine the test runs on.
	at := &clock{at: now}

	stored := st

	// The chat this harness speaks in is one an admin bound, which is what every
	// real install has before a single screen is drawn. Without it the repainter
	// refuses to touch a chat nobody is an audience for, which is the rule.
	if err := stored.Update(func(doc *store.Document) error {
		return doc.AddChat(store.Chat{ID: -100, Title: "the garage", Kind: "group"})
	}); err != nil {
		t.Fatalf("bind the harness chat: %v", err)
	}

	written := &lines{out: t.Logf}
	board := NewBoard(stored, queue, recorder, written.logf)
	board.now = at.now

	return &harness{
		chat: &Chat{
			ChatID:      -100,
			MessageID:   5,
			User:        telegram.User{ID: 2, FirstName: "Dana"},
			FarmName:    "Garage farm",
			Farm:        held,
			Queue:       queue,
			Client:      recorder,
			Guard:       guard,
			Board:       board,
			Pendings:    NewPendings(),
			Outstanding: NewOutstanding(),
			Store:       stored,
			Now:         now,
			Logf:        written.logf,
		},
		sender: recorder,
		farm:   held,
		store:  stored,
		now:    now,
		clock:  at,
		logs:   written,
	}
}

// withControl puts the host's own question about this module behind the handlers:
// may it operate this printer, and what does an administrator do about a no.
func (h *harness) withControl() *access {
	h.access = &access{}

	h.control = NewControl(h.access, "sink:telegram-printer-farm", h.logs.logf)
	h.control.now = h.clock.now

	h.chat.Control = h.control

	return h.access
}

// repainter builds the self-repainting board over this harness's one message, on
// the harness's own clock so a test paints without waiting.
func (h *harness) repainter() *Repainter {
	return NewRepainter(RepaintOptions{
		Board:       h.chat.Board,
		Farm:        h.farm,
		Guard:       h.chat.Guard,
		Control:     h.control,
		Outstanding: h.chat.Outstanding,
		Store:       h.store,
		FarmName:    h.chat.FarmName,
		Now:         h.clock.now,
		Logf:        h.logs.logf,
	})
}

// acknowledges makes a printer answer with another state once it has been read
// reads times: the printer that catches up a beat after the verb arrived.
func (h *harness) acknowledges(id string, reads int, state string, capabilities ...string) {
	h.farm.acknowledges[id] = later{reads: reads, device: deviceRecord(id, state, capabilities...)}
}

// shownIn is the last screen one chat's message was given, and its keyboard: the
// edit if there was one, the posted message otherwise.
func (h *harness) shownIn(t *testing.T, chatID int64) (string, *telegram.InlineKeyboardMarkup) {
	t.Helper()

	h.sender.mu.Lock()
	defer h.sender.mu.Unlock()

	for index := len(h.sender.edits) - 1; index >= 0; index-- {
		if held := h.sender.edits[index]; held.ChatID == chatID {
			return held.Text, held.ReplyMarkup
		}
	}

	for index := len(h.sender.sent) - 1; index >= 0; index-- {
		if held := h.sender.sent[index]; held.ChatID == chatID {
			return held.Text, held.ReplyMarkup
		}
	}

	t.Fatalf("nothing has been drawn in chat %d", chatID)

	return "", nil
}

// messageFor is the id of the message one chat holds for one printer, and of the
// console when device is empty.
func (h *harness) messageFor(t *testing.T, chatID int64, device string) int64 {
	t.Helper()

	view, known := h.store.Doc().ViewFor(chatID, device)
	if !known || view.MessageID == 0 {
		t.Fatalf("chat %d holds no message for %q", chatID, device)
	}

	return view.MessageID
}

// sendsIn is how many messages one chat has had posted into it, which is the count
// the one-message rule is decided by.
func (h *harness) sendsIn(chatID int64) int {
	h.sender.mu.Lock()
	defer h.sender.mu.Unlock()

	found := 0

	for _, held := range h.sender.sent {
		if held.ChatID == chatID {
			found++
		}
	}

	return found
}

// lastSentIn is the text of the most recent message posted to a chat, which is how a
// test reads an answer that is a message rather than a screen.
func (h *harness) lastSentIn(t *testing.T, chatID int64) string {
	t.Helper()

	h.sender.mu.Lock()
	defer h.sender.mu.Unlock()

	for index := len(h.sender.sent) - 1; index >= 0; index-- {
		if h.sender.sent[index].ChatID == chatID {
			return h.sender.sent[index].Text
		}
	}

	t.Fatalf("nothing was posted to chat %d", chatID)

	return ""
}

// editsTo is how many edits one message has had, by id.
func (h *harness) editsTo(messageID int64) int {
	h.sender.mu.Lock()
	defer h.sender.mu.Unlock()

	found := 0

	for _, held := range h.sender.edits {
		if held.MessageID == messageID {
			found++
		}
	}

	return found
}

// drawnIn is the last text one message was given, by id, and its keyboard.
func (h *harness) drawnIn(t *testing.T, messageID int64) (string, *telegram.InlineKeyboardMarkup) {
	t.Helper()

	h.sender.mu.Lock()
	defer h.sender.mu.Unlock()

	for index := len(h.sender.edits) - 1; index >= 0; index-- {
		if held := h.sender.edits[index]; held.MessageID == messageID {
			return held.Text, held.ReplyMarkup
		}
	}

	for index := len(h.sender.sent) - 1; index >= 0; index-- {
		if h.sender.posted[index] == messageID {
			return h.sender.sent[index].Text, h.sender.sent[index].ReplyMarkup
		}
	}

	t.Fatalf("message %d has never been drawn", messageID)

	return "", nil
}

// editsIn is how many edits one chat's message has had.
func (h *harness) editsIn(chatID int64) int {
	h.sender.mu.Lock()
	defer h.sender.mu.Unlock()

	found := 0

	for _, held := range h.sender.edits {
		if held.ChatID == chatID {
			found++
		}
	}

	return found
}

// withPrinter puts one printer in the fleet and its record behind it.
func (h *harness) withPrinter(id, state string, capabilities ...string) {
	h.farm.snapshots = append(h.farm.snapshots, snapshotOf(id, state, true))
	h.farm.records[id] = deviceRecord(id, state, capabilities...)
}

// confirm writes one confirmation exactly as given, including the moment it was
// minted. It is what a test uses to age a nonce or to mint one for another chat,
// which AddConfirmation would refuse to do.
func (h *harness) confirm(held store.Confirmation) string {
	if held.Nonce == "" {
		nonce, err := store.Nonce()
		if err != nil {
			panic(err)
		}

		held.Nonce = nonce
	}

	err := h.store.Update(func(doc *store.Document) error {
		doc.Confirmations = append(doc.Confirmations, held)

		return nil
	})
	if err != nil {
		panic(err)
	}

	return held.Nonce
}

// deviceapiResult is one command's answer from a printer.
func deviceapiResult(ok bool, reason string) deviceapi.Result {
	return deviceapi.Result{OK: ok, MachineReason: reason}
}

// jobsWith is the jobs answer for a printer running one print.
func jobsWith(id string) deviceapi.Jobs {
	return deviceapi.Jobs{Current: &deviceapi.Job{ID: id, State: "PRINTING"}}
}

// allow writes one person onto the allowlist.
func (h *harness) allow(t *testing.T, id int64, role string) {
	t.Helper()

	err := h.store.Update(func(doc *store.Document) error {
		return doc.AddPerson(store.Person{ID: id, Name: "Dana", Role: role, AddedAt: h.now})
	})
	if err != nil {
		t.Fatalf("allow %d: %v", id, err)
	}
}
