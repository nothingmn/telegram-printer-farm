package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// TestADocumentRoundTrips is the ordinary path: what Update writes is what a
// second reader finds.
func TestADocumentRoundTrips(t *testing.T) {
	dir := t.TempDir()

	first, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	err = first.Update(func(doc *store.Document) error {
		if err := doc.AddChat(store.Chat{ID: -1001234, Title: "the garage"}); err != nil {
			return err
		}

		return doc.AddPerson(store.Person{ID: 42, Role: store.RoleAdmin})
	})
	if err != nil {
		t.Fatalf("write the chat and the person: %v", err)
	}

	if err := first.SetOffset(11, 10); err != nil {
		t.Fatalf("set the offset: %v", err)
	}

	second, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	doc := second.Doc()

	if !doc.ChatAllowed(-1001234) {
		t.Fatal("the chat did not survive the write")
	}

	if !doc.IsAdmin(42) {
		t.Fatal("the person did not survive the write")
	}

	if second.NextOffset() != 11 || second.LastHandled() != 10 {
		t.Fatalf("the offset reads %d/%d, want 11/10", second.NextOffset(), second.LastHandled())
	}

	if doc.SchemaVersion != store.Version {
		t.Fatalf("the document carries schema version %d, want %d", doc.SchemaVersion, store.Version)
	}
}

// TestTheOffsetSurvivesARestart is the long poll's place: written after an update
// is handled, and read by the next process rather than by a copy in memory.
func TestTheOffsetSurvivesARestart(t *testing.T) {
	dir := t.TempDir()

	first, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	if err := first.SetOffset(7, 6); err != nil {
		t.Fatalf("set the offset: %v", err)
	}

	// A second reader built from the file, not the writer's own memory.
	restarted, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	if got := restarted.NextOffset(); got != 7 {
		t.Fatalf("a restart asks for offset %d, want 7", got)
	}

	if got := restarted.LastHandled(); got != 6 {
		t.Fatalf("a restart has handled %d, want 6", got)
	}
}

// TestAVersionOneDocumentIsUpgraded steps a document written by the release that
// bound chats with a pairing code up to the current version. The code is dropped
// because nothing can use it any more, and the chats survive because a chat the bot
// already spoke in is still one it may speak in.
func TestAVersionOneDocumentIsUpgraded(t *testing.T) {
	raw := []byte(`{
	  "schema_version": 1,
	  "chats": [{"id": -1001234, "label": "the garage"}],
	  "boards": [{"chat_id": -1001234, "message_id": 9}],
	  "pairing": {"code": "abcd1234", "created_at": "2026-11-27T10:00:00Z"}
	}`)

	doc, err := store.Decode(raw)
	if err != nil {
		t.Fatalf("a version 1 document was refused: %v", err)
	}

	if doc.SchemaVersion != store.Version {
		t.Fatalf("the upgrade left schema version %d, want %d", doc.SchemaVersion, store.Version)
	}

	if !doc.ChatAllowed(-1001234) {
		t.Fatal("the chat did not survive the upgrade")
	}
}

// TestAStoreRefusesADocumentFromANewerRelease is the refusal the schema version
// exists for: without it, a downgrade reads a document it does not understand and
// silently drops what it does not know.
func TestAStoreRefusesADocumentFromANewerRelease(t *testing.T) {
	dir := t.TempDir()

	path := filepath.Join(dir, store.FileName)

	if err := os.WriteFile(path, []byte(`{"schema_version": 99, "whatever": true}`), 0o600); err != nil {
		t.Fatalf("write the newer document: %v", err)
	}

	_, err := store.Open(dir)

	var newer *store.NewerError

	if !errors.As(err, &newer) {
		t.Fatalf("a newer document was not refused by name: %v", err)
	}

	if newer.Found != 99 || newer.This != store.Version {
		t.Fatalf("the refusal names %d and %d, want 99 and %d", newer.Found, newer.This, store.Version)
	}
}

// TestAFailedChangeChangesNothing is the pair to update's write: a change that
// returns an error leaves the running document and the file as they were, so a route
// that reports a failure has failed.
func TestAFailedChangeChangesNothing(t *testing.T) {
	dir := t.TempDir()

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	refusal := errors.New("no")

	err = st.Update(func(doc *store.Document) error {
		if err := doc.AddPerson(store.Person{ID: 42, Role: store.RoleMember}); err != nil {
			return err
		}

		return refusal
	})
	if !errors.Is(err, refusal) {
		t.Fatalf("the change answered %v, want the refusal", err)
	}

	if st.Doc().Allowed(42) {
		t.Fatal("a refused change was applied in memory")
	}

	again, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	if again.Doc().Allowed(42) {
		t.Fatal("a refused change reached the file")
	}
}

// TestTheLastAdminCannotBeRemoved holds the one removal that would lock the door
// for ever.
func TestTheLastAdminCannotBeRemoved(t *testing.T) {
	doc := store.Document{SchemaVersion: store.Version}

	if err := doc.AddPerson(store.Person{ID: 1, Role: store.RoleAdmin}); err != nil {
		t.Fatalf("add the admin: %v", err)
	}

	if err := doc.RemovePerson(1, 1, time.Now()); !errors.Is(err, store.ErrLastAdmin) {
		t.Fatalf("removing the last admin answered %v, want ErrLastAdmin", err)
	}

	if err := doc.AddPerson(store.Person{ID: 2, Role: store.RoleAdmin}); err != nil {
		t.Fatalf("add a second admin: %v", err)
	}

	if err := doc.RemovePerson(1, 2, time.Now()); err != nil {
		t.Fatalf("removing one of two admins was refused: %v", err)
	}
}

// TestAStrangerRingsTheDoorbellOnce is the dedupe the door keeps: ten taps of
// /start are one request, and a refusal is remembered for a day so the same person
// asking again is not announced to every admin a second time.
func TestAStrangerRingsTheDoorbellOnce(t *testing.T) {
	doc := store.Document{SchemaVersion: store.Version}
	now := time.Now()

	request := store.Request{ID: 7, Name: "Robin"}

	fresh, err := doc.AddRequest(request, now)
	if err != nil || !fresh {
		t.Fatalf("the first request answered fresh=%v err=%v, want true and nil", fresh, err)
	}

	fresh, err = doc.AddRequest(request, now.Add(time.Minute))
	if err != nil || fresh {
		t.Fatalf("the second request answered fresh=%v err=%v, want false and nil", fresh, err)
	}

	if err := doc.DenyRequest(7, 1, now); err != nil {
		t.Fatalf("deny: %v", err)
	}

	fresh, err = doc.AddRequest(request, now.Add(time.Hour))
	if err != nil || fresh {
		t.Fatalf("a denied person asking again answered fresh=%v err=%v, want false and nil", fresh, err)
	}

	fresh, err = doc.AddRequest(request, now.Add(store.RequestTTL+time.Minute))
	if err != nil || !fresh {
		t.Fatalf("a denial older than the window answered fresh=%v err=%v, want true and nil", fresh, err)
	}
}

// TestTheDoorIsCapped holds the bound: twenty strangers waiting is already more
// than one admin reads, and the twenty-first is told so rather than held.
func TestTheDoorIsCapped(t *testing.T) {
	doc := store.Document{SchemaVersion: store.Version}
	now := time.Now()

	for id := int64(1); id <= store.MaxRequests; id++ {
		if _, err := doc.AddRequest(store.Request{ID: id}, now); err != nil {
			t.Fatalf("request %d: %v", id, err)
		}
	}

	if _, err := doc.AddRequest(store.Request{ID: 999}, now); !errors.Is(err, store.ErrTooManyRequests) {
		t.Fatalf("the request past the cap answered %v, want ErrTooManyRequests", err)
	}
}

// TestARequestExpiresAndIsDropped is the day the door keeps a request: a stranger
// who asked yesterday and never got an answer is not waiting on an admin today.
func TestARequestExpiresAndIsDropped(t *testing.T) {
	doc := store.Document{SchemaVersion: store.Version}
	now := time.Now()

	if _, err := doc.AddRequest(store.Request{ID: 7}, now); err != nil {
		t.Fatalf("add: %v", err)
	}

	later := now.Add(store.RequestTTL + time.Minute)

	if waiting := doc.PendingRequests(later); len(waiting) != 0 {
		t.Fatalf("%d requests are still pending after the window, want none", len(waiting))
	}

	if dropped := doc.ExpireRequests(later); dropped != 1 {
		t.Fatalf("%d requests were dropped, want 1", dropped)
	}

	if len(doc.Requests) != 0 {
		t.Fatalf("%d requests are left in the document, want none", len(doc.Requests))
	}
}

// TestAConfirmationDiesInAMinute is the nonce's window: callback_data survives for
// ever in a chat's history, so the button's meaning has to expire.
func TestAConfirmationDiesInAMinute(t *testing.T) {
	doc := store.Document{SchemaVersion: store.Version}
	now := time.Now()

	nonce, err := doc.AddConfirmation(store.Confirmation{ChatID: 1, UserID: 2, DeviceID: "d", JobID: "j"}, now)
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	held, ok := doc.ConfirmationByNonce(nonce)
	if !ok {
		t.Fatal("the nonce was not stored")
	}

	if held.Expired(now.Add(30 * time.Second)) {
		t.Fatal("a confirmation expired after thirty seconds")
	}

	if !held.Expired(now.Add(store.ConfirmationTTL + time.Second)) {
		t.Fatal("a confirmation outlived its window")
	}

	if dropped := doc.DropExpiredConfirmations(now.Add(store.ConfirmationTTL + time.Second)); dropped != 1 {
		t.Fatalf("%d confirmations were dropped, want 1", dropped)
	}
}

// TestTheVolumeIsClosed holds the alert setting to its three words.
func TestTheVolumeIsClosed(t *testing.T) {
	doc := store.Document{SchemaVersion: store.Version}

	if got := doc.Volume(5); got != store.VolumeAll {
		t.Fatalf("a chat with no volume reads %q, want %q", got, store.VolumeAll)
	}

	if err := doc.SetVolume(5, "loud"); !errors.Is(err, store.ErrUnknownVolume) {
		t.Fatalf("an unknown volume answered %v, want ErrUnknownVolume", err)
	}

	if err := doc.SetVolume(5, store.VolumeOff); err != nil {
		t.Fatalf("set the volume: %v", err)
	}

	if got := doc.Volume(5); got != store.VolumeOff {
		t.Fatalf("the volume reads %q, want %q", got, store.VolumeOff)
	}
}
