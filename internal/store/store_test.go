package store_test

import (
	"errors"
	"fmt"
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

// TestAVersionTwoDocumentIsUpgraded is the step this release adds. A version 2
// document is one a live 0.2.1 install holds: people, chats, the board each chat
// carries, what was already announced, the requests at the door, the stop
// confirmations, the mutes, the volumes, the offsets and the cursor. Every one of
// them has to arrive on the other side of the upgrade, and the outbox is the only
// thing that is new and empty.
func TestAVersionTwoDocumentIsUpgraded(t *testing.T) {
	raw := []byte(`{
	  "schema_version": 2,
	  "seeded": true,
	  "chats": [{"id": -1001234, "title": "the garage", "kind": "group", "added_at": "2026-11-27T10:00:00Z"}],
	  "people": [
	    {"id": 42, "name": "Robin", "username": "robin", "role": "admin", "added_at": "2026-11-27T10:00:00Z"},
	    {"id": 43, "name": "Sam", "role": "member", "added_by": 42, "added_at": "2026-11-28T09:00:00Z"}
	  ],
	  "removals": [{"person_id": 44, "removed_by": 42, "at": "2026-11-29T09:00:00Z"}],
	  "requests": [{"id": 45, "name": "Alex", "username": "alex", "chat_id": 45, "requested_at": "2026-11-30T09:00:00Z"}],
	  "views": [{"chat_id": -1001234, "message_id": 987, "screen": "card", "device": "0ddba11c", "edited_at": "2026-12-01T09:00:00Z"}],
	  "confirmations": [{"nonce": "abcd1234", "chat_id": -1001234, "user_id": 42, "device_id": "0ddba11c", "job_id": "j-1", "verb": "stop", "issued_at": "2026-12-02T09:00:00Z"}],
	  "alerts": [{"chat_id": -1001234, "volume": "errors"}],
	  "mutes": [{"chat_id": -1001234, "device_id": "0ddba11c", "at": "2026-12-01T09:00:00Z"}],
	  "announced": [{"device_id": "0ddba11c", "job_id": "j-1", "kind": "job.settled", "at": "2026-12-02T15:15:44Z"}],
	  "updates": {"next_offset": 501, "last_handled": 500},
	  "cursor": "cursor-7",
	  "seen": "2026-12-02T15:00:00Z"
	}`)

	doc, err := store.Decode(raw)
	if err != nil {
		t.Fatalf("a version 2 document was refused: %v", err)
	}

	if doc.SchemaVersion != store.Version {
		t.Fatalf("the upgrade left schema version %d, want %d", doc.SchemaVersion, store.Version)
	}

	if len(doc.Outbox) != 0 {
		t.Fatalf("the upgrade wrote %d outbox rows into a document that had none", len(doc.Outbox))
	}

	if !doc.ChatAllowed(-1001234) || !doc.IsAdmin(42) || !doc.Allowed(43) || doc.IsAdmin(43) {
		t.Fatalf("the people and chats came through as %+v and %+v", doc.Chats, doc.People)
	}

	view, ok := doc.ViewFor(-1001234, "0ddba11c")
	if !ok || view.MessageID != 987 || view.Screen != store.ScreenCard {
		t.Fatalf("the printer's message came through as %+v", view)
	}

	if !doc.WasAnnounced("0ddba11c", "j-1", "job.settled") {
		t.Fatal("what had already been announced was lost, so a restart would announce it again")
	}

	if waiting := doc.PendingRequests(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)); len(waiting) != 1 {
		t.Fatalf("%d requests came through the upgrade, want 1", len(waiting))
	}

	if _, ok := doc.ConfirmationByNonce("abcd1234"); !ok {
		t.Fatal("the stop confirmation was lost")
	}

	if got := doc.Volume(-1001234); got != store.VolumeErrors {
		t.Fatalf("the volume came through as %q", got)
	}

	if !doc.Muted(-1001234, "0ddba11c") {
		t.Fatal("the mute was lost")
	}

	if len(doc.Removals) != 1 || doc.Removals[0].PersonID != 44 {
		t.Fatalf("the removals came through as %+v", doc.Removals)
	}

	if doc.Updates.Next != 501 || doc.Updates.Last != 500 {
		t.Fatalf("the offsets came through as %+v", doc.Updates)
	}

	if doc.Cursor != "cursor-7" {
		t.Fatalf("the cursor came through as %q", doc.Cursor)
	}

	if doc.Seen == nil || !doc.Seen.Equal(time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("the reconciled moment came through as %v", doc.Seen)
	}
}

// TestAnUndeliveredNotificationSurvivesAReopen is the whole point of the outbox: the
// row is in the file before the message is queued, and the next process reads it
// back rather than the process that wrote it.
func TestAnUndeliveredNotificationSurvivesAReopen(t *testing.T) {
	dir := t.TempDir()

	first, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	at := time.Date(2026, 12, 2, 15, 15, 46, 0, time.UTC)

	id, err := first.KeepOutbox(store.Outbox{
		ChatID:    -1001234,
		Text:      "✔ Hermes MK4 finished · fence.gcode",
		Kind:      "job.settled",
		JobID:     "job-7",
		CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("keep the notification: %v", err)
	}

	if id == "" {
		t.Fatal("the row was given no id")
	}

	second, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	held := second.Doc().Outbox

	if len(held) != 1 {
		t.Fatalf("%d rows survived the reopen, want 1", len(held))
	}

	if held[0].ID != id || held[0].ChatID != -1001234 || held[0].JobID != "job-7" ||
		held[0].Kind != "job.settled" || !held[0].CreatedAt.Equal(at) {
		t.Fatalf("the row reads %+v after the reopen", held[0])
	}

	// The send succeeded, in the process that came back, and only that row goes.
	if err := second.DropOutbox(id); err != nil {
		t.Fatalf("drop: %v", err)
	}

	if left := second.Doc().Outbox; len(left) != 0 {
		t.Fatalf("%d rows are left after the delivery, want none", len(left))
	}
}

// TestTheOutboxIsCapped holds the bound: a bot that cannot reach Telegram for a
// week drops the oldest message rather than growing the file without end.
func TestTheOutboxIsCapped(t *testing.T) {
	doc := store.Document{SchemaVersion: store.Version}

	last := ""

	for index := 0; index < store.MaxOutbox+5; index++ {
		last = fmt.Sprintf("row-%d", index)

		doc.AddOutbox(store.Outbox{ID: last, ChatID: int64(index)})
	}

	if len(doc.Outbox) != store.MaxOutbox {
		t.Fatalf("the outbox holds %d rows, want %d", len(doc.Outbox), store.MaxOutbox)
	}

	if _, ok := doc.OutboxFor(last); !ok {
		t.Fatal("the newest row was dropped instead of the oldest")
	}

	if doc.Outbox[0].ID != "row-5" {
		t.Fatalf("the oldest row kept reads %q, want the sixth written", doc.Outbox[0].ID)
	}
}

// TestAVersionThreeDocumentIsUpgraded is the upgrade a live 0.2.12 install takes: a
// document with chats, people, views, what was announced and the outbox. Every one of
// them has to arrive on the other side, and the memory is the only thing that is new
// and empty — a module that has just been upgraded has not seen anything printing, and
// a row invented here would be a job nobody printed.
func TestAVersionThreeDocumentIsUpgraded(t *testing.T) {
	raw := []byte(`{
  "schema_version": 3,
  "seeded": true,
  "chats": [{"id": -1001234, "title": "the garage", "kind": "group", "added_at": "2026-11-27T10:00:00Z"}],
  "people": [
    {"id": 42, "name": "Robin", "username": "robin", "role": "admin", "added_at": "2026-11-27T10:00:00Z"},
    {"id": 43, "name": "Sam", "role": "member", "added_by": 42, "added_at": "2026-11-28T09:00:00Z"}
  ],
  "views": [{"chat_id": -1001234, "message_id": 987, "screen": "card", "device": "0ddba11c", "edited_at": "2026-12-01T09:00:00Z"}],
  "announced": [{"device_id": "0ddba11c", "job_id": "j-1", "kind": "job.settled", "at": "2026-12-02T15:15:44Z"}],
  "updates": {"next_offset": 501, "last_handled": 500},
  "outbox": [{"id": "row-1", "chat_id": -1001234, "text": "\u2714 Hermes MK4 finished", "kind": "job.settled", "job_id": "job-7", "created_at": "2026-12-02T15:15:46Z"}],
  "cursor": "cursor-7"
}`)

	doc, err := store.Decode(raw)
	if err != nil {
		t.Fatalf("a version 3 document was refused: %v", err)
	}

	if doc.SchemaVersion != store.Version {
		t.Fatalf("the upgrade left schema version %d, want %d", doc.SchemaVersion, store.Version)
	}

	if len(doc.Memory) != 0 {
		t.Fatalf("the upgrade wrote %d memory rows into a document that had none", len(doc.Memory))
	}

	if !doc.ChatAllowed(-1001234) || !doc.IsAdmin(42) || !doc.Allowed(43) {
		t.Fatalf("the people and chats came through as %+v and %+v", doc.Chats, doc.People)
	}

	view, ok := doc.ViewFor(-1001234, "0ddba11c")
	if !ok || view.MessageID != 987 || view.Screen != store.ScreenCard {
		t.Fatalf("the printer's message came through as %+v", view)
	}

	if !doc.WasAnnounced("0ddba11c", "j-1", "job.settled") {
		t.Fatal("what had already been announced was lost, so a restart would announce it again")
	}

	// The row a version 3 document holds is dropped at the step to 5, which is where a
	// notification stopped being a message of its own: a row that names no printer has
	// no message to go in, and this release will not invent one. Everything else the
	// document holds is asserted above and still comes through.
	if len(doc.Outbox) != 0 {
		t.Fatalf("the upgrade kept %d outbox rows that name no printer: %+v", len(doc.Outbox), doc.Outbox)
	}

	if doc.Updates.Next != 501 || doc.Updates.Last != 500 || doc.Cursor != "cursor-7" {
		t.Fatalf("the offsets and the cursor came through as %+v and %q", doc.Updates, doc.Cursor)
	}
}

// TestAVersionFourDocumentIsUpgraded is the step this release adds, on its own: a
// document written before a notification became a line inside a printer's message.
//
// The outbox is emptied and nothing else is touched. A row from 0.2.x names no printer,
// so there is no message to put it in, and the honest cost of that — stated in the
// changelog rather than smoothed over — is that a line written down and never delivered
// before the upgrade does not arrive after it. The views need no step: a row that names
// a device was already a card, and a row that names none becomes the console.
func TestAVersionFourDocumentIsUpgraded(t *testing.T) {
	raw := []byte(`{
  "schema_version": 4,
  "seeded": true,
  "chats": [{"id": -1001234, "title": "the garage", "kind": "group"}],
  "people": [{"id": 42, "name": "Robin", "role": "admin"}, {"id": 43, "name": "Sam", "role": "member", "added_by": 42}],
  "views": [
    {"chat_id": -1001234, "message_id": 987, "screen": "card", "device": "0ddba11c"},
    {"chat_id": -1001234, "message_id": 988, "screen": "fleet"}
  ],
  "alerts": [{"chat_id": -1001234, "volume": "all"}],
  "mutes": [{"chat_id": -1001234, "device_id": "0ddba11c"}],
  "memory": [{"device_id": "0ddba11c", "file": "fence.gcode", "progress": 62}],
  "announced": [{"device_id": "0ddba11c", "job_id": "j-1", "kind": "job.settled"}],
  "outbox": [{"id": "row-1", "chat_id": -1001234, "text": "\u2714 Hermes MK4 finished", "kind": "job.settled", "job_id": "job-7", "created_at": "2026-12-02T15:15:46Z"}],
  "updates": {"next_offset": 501, "last_handled": 500},
  "cursor": "cursor-7"
}`)

	doc, err := store.Decode(raw)
	if err != nil {
		t.Fatalf("a version 4 document was refused: %v", err)
	}

	if doc.SchemaVersion != store.Version {
		t.Fatalf("the upgrade left schema version %d, want %d", doc.SchemaVersion, store.Version)
	}

	if len(doc.Outbox) != 0 {
		t.Fatalf("a version 4 outbox was carried, and it names no printer: %+v", doc.Outbox)
	}

	printer, ok := doc.ViewFor(-1001234, "0ddba11c")
	if !ok || printer.MessageID != 987 || printer.Screen != store.ScreenCard {
		t.Fatalf("the printer's message came through as %+v", printer)
	}

	console, ok := doc.ViewFor(-1001234, "")
	if !ok || console.MessageID != 988 || console.Screen != store.ScreenFleet {
		t.Fatalf("the console came through as %+v", console)
	}

	if len(doc.Views) != 2 {
		t.Fatalf("the upgrade left %d views, want the console and the card", len(doc.Views))
	}

	if row, known := doc.MemoryFor("0ddba11c"); !known || row.File != "fence.gcode" {
		t.Fatalf("the memory came through as %+v", row)
	}

	if !doc.Muted(-1001234, "0ddba11c") || doc.Volume(-1001234) != store.VolumeAll {
		t.Fatal("the mute or the volume was lost")
	}
}

// TestARememberedPrintSurvivesAReopen is why the memory is in the document and not in
// a field: a restart in the middle of a filament change is exactly when the line has
// nothing else to say, and the print it is standing between has to still be there.
//
// It also holds the two writes together. The filament ask is a second write to the
// same row, and it must not cost the print the row already describes.
func TestARememberedPrintSurvivesAReopen(t *testing.T) {
	dir := t.TempDir()

	first, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	at := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	whole := 62.0

	err = first.Update(func(doc *store.Document) error {
		doc.SetMemory([]store.Memory{{
			DeviceID: "0ddba11c",
			File:     "fence.gcode",
			Progress: &whole,
			Printing: 4320,
			SeenAt:   at,
		}})

		return nil
	})
	if err != nil {
		t.Fatalf("remember the print: %v", err)
	}

	second, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	row, known := second.Doc().MemoryFor("0ddba11c")
	if !known {
		t.Fatal("the remembered print did not survive the reopen")
	}

	if row.File != "fence.gcode" || row.Progress == nil || *row.Progress != whole ||
		row.Printing != 4320 || !row.SeenAt.Equal(at) {
		t.Fatalf("the row reads %+v after the reopen", row)
	}

	if _, known := second.Doc().MemoryFor("another"); known {
		t.Fatal("a printer with no row answered one")
	}

	asked := at.Add(3 * time.Minute)

	err = second.Update(func(doc *store.Document) error {
		doc.NoteFilamentAsked("0ddba11c", asked)

		return nil
	})
	if err != nil {
		t.Fatalf("note the filament ask: %v", err)
	}

	row, _ = second.Doc().MemoryFor("0ddba11c")
	if row.File != "fence.gcode" || !row.AskedFilament.Equal(asked) {
		t.Fatalf("the filament ask cost the row its print: %+v", row)
	}

	// A printer no print has been seen on still gets a row for the ask: the machine in
	// a change nobody has yet watched printing is the one whose line needs it.
	err = second.Update(func(doc *store.Document) error {
		doc.NoteFilamentAsked("fresh", asked)

		return nil
	})
	if err != nil {
		t.Fatalf("note the filament ask for a new printer: %v", err)
	}

	if row, known := second.Doc().MemoryFor("fresh"); !known || !row.AskedFilament.Equal(asked) || row.File != "" {
		t.Fatalf("the row for a printer in a change reads %+v", row)
	}
}

// TestTheMomentAPrinterWasLastHeardSurvivesTheProcess is what a restart needs: the reducer
// dates a printer from the first value it applies, so without this a machine that went
// away at midnight reads as freshly quiet every time the module starts.
func TestTheMomentAPrinterWasLastHeardSurvivesTheProcess(t *testing.T) {
	dir := t.TempDir()

	first, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	heard := time.Date(2026, 12, 11, 0, 36, 18, 0, time.UTC)

	if err := first.Update(func(doc *store.Document) error {
		return doc.NoteHeard("0ddba11c", heard)
	}); err != nil {
		t.Fatalf("note: %v", err)
	}

	// A later read does not move it backwards, and one after it does move it forwards.
	if err := first.Update(func(doc *store.Document) error {
		return doc.NoteHeard("0ddba11c", heard.Add(-time.Hour))
	}); err != nil {
		t.Fatalf("note backwards: %v", err)
	}

	if err := first.Update(func(doc *store.Document) error {
		return doc.NoteHeard("0ddba11c", heard.Add(time.Minute))
	}); err != nil {
		t.Fatalf("note forwards: %v", err)
	}

	second, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	held, known := second.Doc().HeardAt("0ddba11c")
	if !known {
		t.Fatal("the printer was never heard from, after being heard from")
	}

	if !held.Equal(heard.Add(time.Minute)) {
		t.Fatalf("the last contact is %s, want %s", held, heard.Add(time.Minute))
	}

	if _, known := second.Doc().HeardAt("nothing"); known {
		t.Fatal("a printer that was never heard from has a last contact")
	}
}

// TestAVersionFiveDocumentIsUpgraded is the step this release adds on its own: a document
// written before the module remembered when it last heard a printer. The new list is
// empty and every other member passes through as written.
func TestAVersionFiveDocumentIsUpgraded(t *testing.T) {
	raw := []byte(`{
  "schema_version": 5,
  "seeded": true,
  "chats": [{"id": -1001234, "title": "the garage", "kind": "group"}],
  "people": [{"id": 42, "name": "Robin", "role": "admin"}],
  "views": [{"chat_id": -1001234, "message_id": 987, "screen": "fleet"}],
  "announced": [{"device_id": "0ddba11c", "job_id": "j-1", "kind": "job.settled"}],
  "updates": {"next_offset": 501, "last_handled": 500},
  "cursor": "cursor-7"
}`)

	doc, err := store.Decode(raw)
	if err != nil {
		t.Fatalf("a version 5 document was refused: %v", err)
	}

	if doc.SchemaVersion != store.Version {
		t.Fatalf("the upgrade left schema version %d, want %d", doc.SchemaVersion, store.Version)
	}

	if len(doc.People) != 1 || doc.People[0].Name != "Robin" {
		t.Fatalf("the upgrade changed the allowlist: %+v", doc.People)
	}

	if len(doc.Views) != 1 || len(doc.Announced) != 1 || doc.Cursor != "cursor-7" {
		t.Fatalf("the upgrade dropped a member: views %+v announced %+v cursor %q", doc.Views, doc.Announced, doc.Cursor)
	}

	if len(doc.Heard) != 0 {
		t.Fatalf("a document that recorded no contact gained %+v", doc.Heard)
	}
}

// TestAPrinterThatWobblesIsMentionedOnceInEightHours is the operator's rule: going away is
// worth a line, a machine flapping on and off is not worth one per flap.
func TestAPrinterThatWobblesIsMentionedOnceInEightHours(t *testing.T) {
	doc := store.Document{SchemaVersion: store.Version}
	window := 8 * time.Hour
	six := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)

	if !doc.QuietDue("0ddba11c", six, window) {
		t.Fatal("a printer nobody has been told about is not due")
	}

	doc.MarkToldQuiet("0ddba11c", six)

	for _, wobble := range []time.Duration{time.Minute, 2 * time.Hour, 7*time.Hour + 59*time.Minute} {
		if doc.QuietDue("0ddba11c", six.Add(wobble), window) {
			t.Fatalf("the printer was due again %s after being mentioned", wobble)
		}
	}

	if len(doc.Announced) != 1 {
		t.Fatalf("%d rows were added for one printer, want one", len(doc.Announced))
	}

	if !doc.QuietDue("0ddba11c", six.Add(window), window) {
		t.Fatal("a printer away for eight hours is still not due")
	}

	// The row moves forward rather than accumulating, so a machine that wobbles all week
	// does not fill the ledger.
	doc.MarkToldQuiet("0ddba11c", six.Add(window))

	if len(doc.Announced) != 1 {
		t.Fatalf("the ledger holds %d rows after a second mention, want one", len(doc.Announced))
	}

	if told, ok := doc.LastToldQuiet("0ddba11c"); !ok || !told.Equal(six.Add(window)) {
		t.Fatalf("the last mention is %s (known %v), want %s", told, ok, six.Add(window))
	}
}

// TestTheQuietWindowSurvivesARestart is what stops a restart from re-announcing an absence
// that has already been mentioned.
func TestTheQuietWindowSurvivesARestart(t *testing.T) {
	dir := t.TempDir()

	first, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	at := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)

	if err := first.Update(func(doc *store.Document) error {
		doc.MarkToldQuiet("0ddba11c", at)

		return nil
	}); err != nil {
		t.Fatalf("mark: %v", err)
	}

	second, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	if second.Doc().QuietDue("0ddba11c", at.Add(time.Hour), 8*time.Hour) {
		t.Fatal("a restart made the module ready to mention the same absence again")
	}
}

// TestAReturnClosesTheAbsenceThatWasMentioned pairs the two lines: an absence that was told
// to the chats ends with a line saying the printer answers again, and an absence nobody was
// told about ends with nothing.
func TestAReturnClosesTheAbsenceThatWasMentioned(t *testing.T) {
	doc := store.Document{SchemaVersion: store.Version}
	at := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	window := 8 * time.Hour

	if doc.BackDue("0ddba11c") {
		t.Fatal("a printer nothing was said about cannot be reported back")
	}

	doc.MarkToldQuiet("0ddba11c", at)

	if !doc.BackDue("0ddba11c") {
		t.Fatal("a printer whose absence was mentioned did not get its return")
	}

	doc.MarkToldBack("0ddba11c", at.Add(time.Minute))

	if doc.BackDue("0ddba11c") {
		t.Fatal("the same absence was closed twice")
	}

	// A second absence inside the quiet window is silent, so its return must be silent too:
	// one story, two lines, then nothing while the machine wobbles.
	silent := at.Add(3 * time.Hour)

	if doc.QuietDue("0ddba11c", silent, window) {
		t.Fatal("a printer inside its quiet window was mentioned again")
	}

	// Eight hours on, the next absence is news, and its return closes it.
	later := at.Add(window + time.Hour)
	if !doc.QuietDue("0ddba11c", later, window) {
		t.Fatal("a printer away for nine hours is still silent")
	}

	doc.MarkToldQuiet("0ddba11c", later)

	if !doc.BackDue("0ddba11c") {
		t.Fatal("the second absence was mentioned and its return was not")
	}

	if len(doc.Announced) != 2 {
		t.Fatalf("the ledger holds %d rows, want one for each kind", len(doc.Announced))
	}
}
