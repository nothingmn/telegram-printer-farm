package store_test

import (
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// seedRemoval builds the state a farm reaches: an admin, a member whose private chat
// an admin bound and whose board is open, and the staff group.
func seedRemoval(t *testing.T) *store.Store {
	t.Helper()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	if err := st.Update(func(doc *store.Document) error {
		if err := doc.AddPerson(store.Person{ID: 7, Name: "Ada", Role: store.RoleAdmin}); err != nil {
			return err
		}

		if err := doc.AddPerson(store.Person{ID: 9, Name: "Bo", Role: store.RoleMember}); err != nil {
			return err
		}

		if err := doc.AddChat(store.Chat{ID: 9, Kind: "private"}); err != nil {
			return err
		}

		if err := doc.AddChat(store.Chat{ID: -100, Title: "the garage", Kind: "group"}); err != nil {
			return err
		}

		doc.SetView(store.View{ChatID: 9, MessageID: 11, Screen: store.ScreenFleet})
		doc.SetView(store.View{ChatID: -100, MessageID: 12, Screen: store.ScreenFleet})

		doc.AddOutbox(store.Outbox{ID: "gone", ChatID: 9, Text: "for Bo", CreatedAt: time.Now().UTC()})
		doc.AddOutbox(store.Outbox{ID: "group", ChatID: -100, Text: "for the garage", CreatedAt: time.Now().UTC()})

		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	return st
}

// TestRemovingAPersonTakesTheirChatAndWhatsWaitingForIt is the finding that refused
// 0.2.3: removal stopped what somebody could do and not what they received. Their
// private chat stayed an audience, their board kept being rewritten, and a queued
// notification still went out.
func TestRemovingAPersonTakesTheirChatAndWhatsWaitingForIt(t *testing.T) {
	st := seedRemoval(t)

	if err := st.Update(func(doc *store.Document) error {
		return doc.RemovePerson(9, 7, time.Now())
	}); err != nil {
		t.Fatalf("remove: %v", err)
	}

	doc := st.Doc()

	if _, bound := doc.ChatByID(9); bound {
		t.Fatalf("the removed person's private chat is still an audience")
	}

	if _, bound := doc.ChatByID(-100); !bound {
		t.Fatalf("the staff group was dropped along with the person")
	}

	if _, held := doc.ViewFor(9, ""); held {
		t.Fatalf("the removed person's screen is still held")
	}

	if _, held := doc.ViewFor(-100, ""); !held {
		t.Fatalf("the group's screen was dropped along with the person")
	}

	if _, waiting := doc.OutboxFor("gone"); waiting {
		t.Fatalf("a notification for the removed person is still waiting to be sent")
	}

	if _, waiting := doc.OutboxFor("group"); !waiting {
		t.Fatalf("the group's notification was dropped along with the person")
	}
}

// TestSpeaksInIsBoundOrAdmitted is the rule the repainter and the replay both ask: a
// chat is one this bot speaks in because an admin bound it, or because it is the
// private chat of somebody admitted — and for no other reason.
func TestSpeaksInIsBoundOrAdmitted(t *testing.T) {
	st := seedRemoval(t)

	if err := st.Update(func(doc *store.Document) error {
		// A screen left behind in a chat nobody bound and nobody admitted.
		doc.SetView(store.View{ChatID: 105, MessageID: 13, Screen: store.ScreenFleet})

		return nil
	}); err != nil {
		t.Fatalf("save a stray view: %v", err)
	}

	doc := st.Doc()

	cases := map[string]struct {
		chat  int64
		allow bool
	}{
		"the group an admin bound":      {-100, true},
		"the member's own private chat": {9, true},
		"a stranger's saved screen":     {105, false},
	}

	for name, held := range cases {
		if got := doc.SpeaksIn(held.chat); got != held.allow {
			t.Errorf("%s: SpeaksIn(%d) = %v, want %v", name, held.chat, got, held.allow)
		}
	}
}

// TestPruneRemovedDropsWhatAnOlderReleaseLeft is the upgrade path: before this release
// a removal left the person's chat bound, their board held and their notifications
// waiting, and nothing went back for them. One pass at start-up clears it.
func TestPruneRemovedDropsWhatAnOlderReleaseLeft(t *testing.T) {
	st := seedRemoval(t)

	// The state an older release left: the person is gone from the allowlist and the
	// removal is on record, but their chat, screen and notification are still here.
	if err := st.Update(func(doc *store.Document) error {
		people := doc.People[:0]

		for _, person := range doc.People {
			if person.ID != 9 {
				people = append(people, person)
			}
		}

		doc.People = people
		doc.Removals = append(doc.Removals, store.Removal{PersonID: 9, RemovedBy: 7})

		dropped := doc.PruneRemoved()

		if dropped != 1 {
			t.Fatalf("the prune dropped %d chats, want 1", dropped)
		}

		return nil
	}); err != nil {
		t.Fatalf("prune: %v", err)
	}

	doc := st.Doc()

	if _, bound := doc.ChatByID(9); bound {
		t.Fatalf("the removed person's chat survived the prune")
	}

	if _, held := doc.ViewFor(9, ""); held {
		t.Fatalf("the removed person's screen survived the prune")
	}

	if _, waiting := doc.OutboxFor("gone"); waiting {
		t.Fatalf("a notification for the removed person survived the prune")
	}

	if _, bound := doc.ChatByID(-100); !bound {
		t.Fatalf("the prune took the staff group with it")
	}
}

// TestPruneRemovedLeavesSomebodyWhoCameBack: a removal is a record, not an eviction.
func TestPruneRemovedLeavesSomebodyWhoCameBack(t *testing.T) {
	st := seedRemoval(t)

	if err := st.Update(func(doc *store.Document) error {
		doc.Removals = append(doc.Removals, store.Removal{PersonID: 9, RemovedBy: 7})

		if dropped := doc.PruneRemoved(); dropped != 0 {
			t.Fatalf("the prune dropped %d chats for somebody still admitted", dropped)
		}

		return nil
	}); err != nil {
		t.Fatalf("prune: %v", err)
	}

	if _, bound := st.Doc().ChatByID(9); !bound {
		t.Fatalf("an admitted person's chat was pruned")
	}
}
