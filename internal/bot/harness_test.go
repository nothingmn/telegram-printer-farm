package bot

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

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
	next    int64
	fail    error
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

	return telegram.Message{MessageID: params.MessageID, Chat: telegram.Chat{ID: params.ChatID}}, nil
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

// farm is the printers a handler sees, with every call recorded.
type farm struct {
	snapshots []printer.Snapshot
	records   map[string]deviceapi.Device
	jobs      map[string]deviceapi.Jobs
	history   []deviceapi.Job

	commandResult deviceapi.Result
	commandErr    error

	mu       sync.Mutex
	commands []string
	reads    int
}

func (f *farm) Snapshots() []printer.Snapshot { return f.snapshots }

func (f *farm) Record(_ context.Context, id string) (deviceapi.Device, error) {
	f.mu.Lock()
	f.reads++
	f.mu.Unlock()

	device, known := f.records[id]
	if !known {
		return deviceapi.Device{}, context.Canceled
	}

	return device, nil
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

func (f *farm) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.commands...)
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

// harness is one chat with everything behind it.
type harness struct {
	chat   *Chat
	sender *sender
	farm   *farm
	store  *store.Store
	now    time.Time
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
		jobs:          map[string]deviceapi.Jobs{},
		commandResult: deviceapi.Result{OK: true},
	}

	recorder := &sender{}
	queue := &syncQueue{}

	now := time.Date(2026, 11, 27, 12, 4, 0, 0, time.UTC)

	stored := st

	board := NewBoard(stored, queue, recorder, t.Logf)

	return &harness{
		chat: &Chat{
			ChatID:    -100,
			MessageID: 5,
			User:      telegram.User{ID: 2, FirstName: "Dana"},
			FarmName:  "Garage farm",
			Farm:      held,
			Queue:     queue,
			Client:    recorder,
			Guard:     guard,
			Board:     board,
			Store:     stored,
			Now:       now,
			Logf:      t.Logf,
		},
		sender: recorder,
		farm:   held,
		store:  stored,
		now:    now,
	}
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
