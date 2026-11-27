package bot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// getChat is a fake Telegram that answers what it was told to answer, and counts what it
// was asked. It is how a test tells "the ask happened once" from "the ask happened on
// every screen".
type getChat struct {
	mu     sync.Mutex
	answer map[int64]telegram.Chat
	err    error
	asks   []int64
}

func (g *getChat) GetChat(_ context.Context, chatID int64) (telegram.Chat, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.asks = append(g.asks, chatID)

	if g.err != nil {
		return telegram.Chat{}, g.err
	}

	return g.answer[chatID], nil
}

func (g *getChat) asked() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]int64(nil), g.asks...)
}

// TestTheSeededAdminsProfileIsFilledInFromTheirNextUpdate is the row the operator
// rejected — "502225909 — admin" — and the first of the two lanes that fixes it: the
// update that person sends carries their own name, and it is recorded as it arrives.
func TestTheSeededAdminsProfileIsFilledInFromTheirNextUpdate(t *testing.T) {
	f := newFixture(t)

	if err := f.auth.Seed(502225909); err != nil {
		t.Fatalf("seed: %v", err)
	}

	person, known := f.store.Doc().PersonByID(502225909)
	if !known {
		t.Fatal("the seeded admin is not on the list")
	}

	if person.Name != "" {
		t.Fatalf("the seeded admin was given a name nobody said: %q", person.Name)
	}

	f.runner.profiles = NewProfile(f.store, &getChat{}, t.Logf)

	update := fleetUpdate(1, 502225909, "private")
	update.Message.From.FirstName = "Rob"
	update.Message.From.LastName = "Chartier"
	update.Message.From.Username = "robchartier"

	f.runner.handle(context.Background(), update)

	person, _ = f.store.Doc().PersonByID(502225909)

	if person.Name != "Rob Chartier" || person.Username != "robchartier" {
		t.Fatalf("the admin reads as %q @%q, want Rob Chartier @robchartier", person.Name, person.Username)
	}
}

// TestAGetChatFillsInAProfileTheStoreNeverLearned is the second lane: at start, and when
// the people screen is opened, Telegram is asked who somebody is — once per person.
func TestAGetChatFillsInAProfileTheStoreNeverLearned(t *testing.T) {
	h := newHarness(t)

	auth := NewAuthorizer(h.store, h.logs.logf)
	if err := auth.Seed(502225909); err != nil {
		t.Fatalf("seed: %v", err)
	}

	asked := &getChat{answer: map[int64]telegram.Chat{
		502225909: {
			ID: 502225909, Type: "private", FirstName: "Rob", LastName: "Chartier", Username: "robchartier",
		},
	}}

	profiles := NewProfile(h.store, asked, h.logs.logf)
	profiles.Fill(context.Background(), auth.People())

	person, _ := h.store.Doc().PersonByID(502225909)

	if person.Name != "Rob Chartier" || person.Username != "robchartier" {
		t.Fatalf("the admin reads as %q @%q, want Rob Chartier @robchartier", person.Name, person.Username)
	}

	// A screen opened again asks nothing: the answer is in the store, and the ask is one
	// per person per process.
	profiles.Fill(context.Background(), h.store.Doc().PeopleList())

	if got := asked.asked(); len(got) != 1 {
		t.Fatalf("getChat was asked %v, want one question", got)
	}
}

// TestARefusedGetChatIsLoggedOnceAndNotRetried is what a bot meets for somebody who has
// never messaged it: one line, the id still on the screen, and nothing looping.
func TestARefusedGetChatIsLoggedOnceAndNotRetried(t *testing.T) {
	h := newHarness(t)

	auth := NewAuthorizer(h.store, h.logs.logf)
	if err := auth.Seed(502225909); err != nil {
		t.Fatalf("seed: %v", err)
	}

	asked := &getChat{err: errors.New("telegram: getChat answered 400: Bad Request: chat not found")}

	profiles := NewProfile(h.store, asked, h.logs.logf)
	profiles.Fill(context.Background(), auth.People())
	profiles.Fill(context.Background(), auth.People())

	if got := asked.asked(); len(got) != 1 {
		t.Fatalf("getChat was asked %v after a refusal, want one question", got)
	}

	if held := h.logs.count("would not say who person 502225909 is"); held != 1 {
		t.Fatalf("the refusal was logged %d times, want 1: %v", held, h.logs.all())
	}

	person, _ := h.store.Doc().PersonByID(502225909)

	if person.Name != "" {
		t.Fatalf("a refusal invented a name: %q", person.Name)
	}
}

// TestThePeopleScreenAsksTelegramForAProfileItDoesNotHold is the screen the operator
// opened: the ask happens as the screen is drawn, and the row it draws afterwards is a
// person rather than a number and a role.
func TestThePeopleScreenAsksTelegramForAProfileItDoesNotHold(t *testing.T) {
	h := newHarness(t)
	h.chat.User = telegram.User{ID: 2, FirstName: "Dana"}

	err := h.store.Update(func(doc *store.Document) error {
		if err := doc.AddPerson(store.Person{ID: 2, Role: store.RoleAdmin, AddedAt: h.now}); err != nil {
			return err
		}

		return doc.AddPerson(store.Person{ID: 7, Role: store.RoleMember, AddedAt: h.now})
	})
	if err != nil {
		t.Fatalf("fill the allowlist: %v", err)
	}

	asked := &getChat{answer: map[int64]telegram.Chat{
		2: {ID: 2, Type: "private", FirstName: "Dana", LastName: "Voss"},
		7: {ID: 7, Type: "private", FirstName: "Robin", Username: "robin"},
	}}

	h.chat.Profiles = NewProfile(h.store, asked, h.logs.logf)

	if err := people(context.Background(), h.chat); err != nil {
		t.Fatalf("open /people: %v", err)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	for _, want := range []string{"Dana Voss · admin", "Robin @robin · member"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the people screen %q does not say %q", text, want)
		}
	}
}
