// Package store is this module's own configuration: one JSON document, in the
// writable directory the operator granted, with a schema version stamped from
// the first commit.
//
// The host's settings are a startup snapshot delivered once, and a save is a
// restart. Everything that changes while the module runs — who may talk to the
// bot, the join requests waiting on an admin, the console and the card of every
// printer a chat has been shown, the long poll's place, the bus cursor, the stop
// confirmations, the news that has been written down and not yet drawn, and what
// each printer was last seen printing — is this document's business, not the
// manifest's.
//
// # The rules this package keeps
//
//   - One file, read whole and written whole. Never a partial patch: half a
//     document after a power cut is a module that cannot start.
//   - Written to a temporary file and renamed over the old one, at 0600, so a
//     reader sees the old document or the new one and nothing between.
//   - A document from a newer release is refused by name, quoting both
//     numbers. Without that refusal a downgrade silently reads a document it
//     does not understand and drops what it does not know.
//   - The version member is read leniently so that version 0 — the same
//     document with the member absent — can be recognised at all. Everything
//     else is strict: an unknown key is a refusal, because a typo that parses
//     is worse than a document that will not.
//   - Store first, running set second. Update writes the file and only then
//     makes the new document the one this process answers from, so a write that
//     fails never leaves a change that looks applied and is gone at the next
//     restart.
package store

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Version is the schema version this release writes. Step it through the
// upgrades table below; never jump it.
//
// 5 is the release that turned a notification into a line inside a printer's own
// message. The row it wrote down grew the printer it belongs to and the moment it
// stops being news, which is a shape an earlier release would refuse to read (it
// decodes with unknown fields disallowed), so the version steps with it.
const Version = 6

// FileName is the document's name inside the granted directory.
const FileName = "telegram-printer-farm.json"

// The two roles a person may hold. There are exactly two, and the operator's
// decision of 2026-11-27 is that there are no more: an admin may admit and
// remove people, and a member controls every printer the module was granted.
// There is no per-printer and no per-action permission, and this list is the
// whole of it.
const (
	// RoleAdmin may admit a person, remove a person, and do everything a
	// member may do.
	RoleAdmin = "admin"
	// RoleMember controls every printer and may not admit or remove anybody.
	RoleMember = "member"
)

// The bounds the door keeps. A pending request older than RequestTTL has
// expired without an answer, and a stranger who asks again after that is a new
// request. MaxRequests caps what one bot will hold: twenty strangers waiting on
// one admin is already more than a person reads.
const (
	RequestTTL       = 24 * time.Hour
	MaxRequests      = 20
	MaxConfirmations = 64
	MaxAnnounced     = 256
	MaxRemovals      = 64
	// MaxOutbox caps what one document holds of messages that never left. A bot
	// that cannot reach Telegram for a week must not grow a file without end,
	// and the oldest of them is a message the resume window would drop at the
	// next start anyway.
	MaxOutbox = 256
	// MaxMemory caps what one document holds of printers' last prints. A farm
	// remembers the printers it has and a row is a few words, so this is a bound
	// against a document that grows without end rather than a limit anyone meets.
	MaxMemory = 64
)

// Heard is the last moment this module heard from one printer: a record that said it was
// connected, or a telemetry window that carried a value. It is what dates an absent
// printer after a restart.
type Heard struct {
	DeviceID string    `json:"device_id"`
	At       time.Time `json:"at"`
}

// The refusals this package reports about the store itself, as opposed to what
// a caller asked it to change.
var (
	// ErrNoDirectory reports a module the operator granted no writable
	// directory. It is a supported state: such a module runs on its settings
	// and refuses every write.
	ErrNoDirectory = errors.New("store: the module was granted no data directory")

	// ErrDuplicateChat reports a chat id the document already holds.
	ErrDuplicateChat = errors.New("store: that chat is already the farm's chat")

	// ErrNoSuchChat reports a chat id the document does not hold.
	ErrNoSuchChat = errors.New("store: that chat is not the farm's chat")

	// ErrDuplicatePerson reports a user id the allowlist already holds.
	ErrDuplicatePerson = errors.New("store: that person is already allowed")

	// ErrNoSuchPerson reports a user id the allowlist does not hold.
	ErrNoSuchPerson = errors.New("store: that person is not allowed")

	// ErrLastAdmin reports the removal of the only admin. A farm with no admin
	// is a farm nobody can admit anybody to again.
	ErrLastAdmin = errors.New("store: that person is the last admin")

	// ErrTooManyRequests reports a full door.
	ErrTooManyRequests = errors.New("store: too many people are already waiting")

	// ErrNoSuchRequest reports a request the door does not hold.
	ErrNoSuchRequest = errors.New("store: no such join request")

	// ErrNoConfirmation reports a nonce the module does not hold, which is a
	// button from a message this module no longer stands behind.
	ErrNoConfirmation = errors.New("store: no such confirmation")

	// ErrUnknownVolume reports an alert volume outside the closed set.
	ErrUnknownVolume = errors.New("store: that is not an alert volume")

	// ErrTooManyHeard reports a document that already remembers the last contact of
	// every printer it is allowed to hold.
	ErrTooManyHeard = errors.New("store: too many printers' last contact are already held")
)

// NewerError reports a document written by a newer release. It is the refusal
// the schema version exists for.
type NewerError struct {
	// Found is the version the document carries.
	Found int
	// This is the newest version this release reads.
	This int
}

// Error renders the refusal naming both numbers.
func (e *NewerError) Error() string {
	return fmt.Sprintf("store: the document was written by a newer release (schema version %d) and this release reads up to %d",
		e.Found, e.This)
}

// CorruptError reports a document this release cannot read at all.
type CorruptError struct {
	Reason string
	Err    error
}

// Error renders what could not be read.
func (e *CorruptError) Error() string {
	if e.Err != nil {
		return "store: the document cannot be read: " + e.Reason + ": " + e.Err.Error()
	}

	return "store: the document cannot be read: " + e.Reason
}

// Unwrap returns the underlying decoder error, so a caller can test it.
func (e *CorruptError) Unwrap() error { return e.Err }

// Chat is one Telegram chat the bot speaks in: the group the staff share, or
// the operator's own DM. The lines about its printers are drawn here, and its
// console and one message per printer live here.
type Chat struct {
	ID      int64     `json:"id"`
	Title   string    `json:"title,omitempty"`
	Kind    string    `json:"kind,omitempty"`
	AddedAt time.Time `json:"added_at,omitempty"`
}

// Person is one human the bot answers, named by the numeric user id Telegram
// gives them and by nothing else. A username changes and is not unique over
// time, so the id is the identity and the words beside it are for a screen.
type Person struct {
	ID       int64     `json:"id"`
	Name     string    `json:"name,omitempty"`
	Username string    `json:"username,omitempty"`
	Role     string    `json:"role"`
	AddedBy  int64     `json:"added_by,omitempty"`
	AddedAt  time.Time `json:"added_at,omitempty"`
}

// IsAdmin reports whether this person may admit and remove.
func (p Person) IsAdmin() bool { return p.Role == RoleAdmin }

// Request is one stranger waiting to be let in. A denied request is kept, with
// DeniedAt set, so the same person asking again is not announced to every admin
// a second time.
type Request struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name,omitempty"`
	Username    string     `json:"username,omitempty"`
	ChatID      int64      `json:"chat_id,omitempty"`
	RequestedAt time.Time  `json:"requested_at"`
	DeniedAt    *time.Time `json:"denied_at,omitempty"`
	DeniedBy    int64      `json:"denied_by,omitempty"`
}

// Pending reports a request nobody has answered.
func (r Request) Pending() bool { return r.DeniedAt == nil }

// Expired reports a request past its window.
func (r Request) Expired(at time.Time) bool {
	return at.Sub(r.RequestedAt) > RequestTTL
}

// Removal is one person taken off the allowlist, with who did it and when. A row
// that is only deleted leaves nobody able to say who removed whom.
type Removal struct {
	PersonID int64 `json:"person_id"`
	// RemovedBy is the numeric Telegram id of the admin who did it, and zero for a
	// removal made through a route, whose caller is the host's principal rather
	// than a person this module can name.
	RemovedBy int64     `json:"removed_by"`
	At        time.Time `json:"at"`
}

// View is one message this bot owns in one chat: the id it was posted as, and which
// screen it currently draws. Every navigation edits a message, so a chat holds a
// fixed handful of messages rather than a scroll of them.
//
// There are two kinds, told apart by Device. A view with an empty Device is the
// chat's console: the menu, the fleet, the prints that ended, the alerts, the people.
// A view with a Device is that printer's own message, which shows its card and
// nothing else. One chat therefore holds one console and one message per printer it
// has been shown, and (chat, device) is the key both of them are found by. The
// on-disk shape did not change for this: Device was already the field a card
// recorded, so an upgrade reinterprets the rows a 0.2.x document holds rather than
// rewriting them.
type View struct {
	ChatID    int64     `json:"chat_id"`
	MessageID int64     `json:"message_id"`
	Screen    string    `json:"screen,omitempty"`
	Device    string    `json:"device,omitempty"`
	Person    int64     `json:"person,omitempty"`
	EditedAt  time.Time `json:"edited_at,omitempty"`
}

// The screens one of a chat's messages can draw. They are words a callback and a
// log line switch on, so the list is closed.
const (
	ScreenFleet  = "fleet"
	ScreenCard   = "card"
	ScreenStop   = "stop"
	ScreenJobs   = "jobs"
	ScreenAlerts = "alerts"
	ScreenPeople = "people"
	ScreenPerson = "person"
	ScreenHelp   = "help"
	ScreenMenu   = "menu"
	// ScreenDialog is the confirmation a press on one of the machine's own buttons
	// draws. It is its own word rather than a second use of ScreenStop because the
	// two screens answer different questions, and a log line or a refresh that could
	// not tell them apart would have to guess which key it is standing behind.
	ScreenDialog = "dialog"
	// ScreenGone is the page a printer's message shows once the machine is no longer
	// in the farm. It is on the printer's own message and not on the console, so it
	// names the printer the message is about and is repainted back into a card if the
	// machine comes back.
	ScreenGone = "gone"
)

// Confirmation is one pending destructive action: the nonce a button carries,
// who pressed it, which chat it was pressed in, which printer and which print
// it was drawn against, and when it dies.
type Confirmation struct {
	Nonce    string    `json:"nonce"`
	ChatID   int64     `json:"chat_id"`
	UserID   int64     `json:"user_id"`
	DeviceID string    `json:"device_id"`
	JobID    string    `json:"job_id,omitempty"`
	Verb     string    `json:"verb"`
	IssuedAt time.Time `json:"issued_at"`
}

// ConfirmationTTL is how long a stop confirmation lives. It is short because
// callback_data survives for ever in a chat's history: a Stop button from
// Tuesday is pressable on Friday, when the printer is running a different job.
const ConfirmationTTL = 60 * time.Second

// Expired reports a confirmation past its window.
func (c Confirmation) Expired(at time.Time) bool { return at.Sub(c.IssuedAt) > ConfirmationTTL }

// The closed set of alert volumes a chat may hold.
const (
	// VolumeAll announces a print starting, ending and needing a person.
	VolumeAll = "all"
	// VolumeErrors announces a print that ended badly and one that needs a
	// person. It is silent on started, finished and cancelled.
	VolumeErrors = "errors"
	// VolumeOff announces nothing.
	VolumeOff = "off"
)

// Valid reports whether v is a member of the closed set.
func ValidVolume(v string) bool {
	return v == VolumeAll || v == VolumeErrors || v == VolumeOff
}

// Alert is one chat's volume.
type Alert struct {
	ChatID int64  `json:"chat_id"`
	Volume string `json:"volume"`
}

// Mute is one printer a chat does not want to hear about.
type Mute struct {
	ChatID   int64     `json:"chat_id"`
	DeviceID string    `json:"device_id"`
	At       time.Time `json:"at,omitempty"`
}

// Announced is one print transition this module has already told somebody
// about. It is what makes a restart a baseline rather than a replay: a job whose
// id and kind are here is not news, whatever a resumed stream hands over.
type Announced struct {
	DeviceID string    `json:"device_id"`
	JobID    string    `json:"job_id"`
	Kind     string    `json:"kind"`
	At       time.Time `json:"at,omitempty"`
}

// KindQuiet is the announced kind for a printer that stopped reporting. It sits in the
// same ledger as the print transitions, with no job id, because what was told is that a
// machine is not answering rather than anything about a print.
const KindQuiet = "printer.lost"

// KindBack is the announced kind for that printer answering again. It is the other half of
// the pair: an absence that was mentioned deserves its end, and one that was never mentioned
// must not end with a line nobody can place.
const KindBack = "printer.back"

// Updates is where the long poll has reached.
//
// Next is the offset to ask for: Telegram confirms every update below it. Last
// is the highest update id this module has finished handling.
//
// Two numbers rather than one because the two failures are different. The
// offset is only advanced after an update is handled, so a crash cannot drop a
// command; and the last handled id is written beside it, so an update the
// server hands over twice — which it does after a restart — is not acted on
// twice. A stop command that runs twice is not a harmless duplicate.
type Updates struct {
	Next int64 `json:"next_offset,omitempty"`
	Last int64 `json:"last_handled,omitempty"`
}

// Outbox is one line this module wrote down as news and has not yet shown in the
// chat it belongs to.
//
// It exists because a queued line is not a delivered one. The queue is memory: a
// restart, a crash or a kill takes whatever was waiting in it, and the announced
// ledger says the print was already told so nothing ever asks again. This row is
// written before the message it belongs to is asked to redraw, and removed only when
// that edit returned nil, so a line that never reached a message is still here when
// the process comes back.
//
// The id is a nonce, so the row a paint has finished is the row that paint started
// from and not another one that happens to say the same words.
type Outbox struct {
	ID     string `json:"id"`
	ChatID int64  `json:"chat_id"`
	Text   string `json:"text"`
	// DeviceID is the printer whose message this line belongs in, and it is what
	// makes the row deliverable now that a notification is an edit and not a
	// message of its own. A row written by 0.2.x carries none: there was no
	// printer message to put it in, so the upgrade to schema 5 drops those.
	DeviceID string `json:"device_id,omitempty"`
	// Until is when this line stops being news. A print that started is worth a
	// line above a card for a few minutes and is clutter in a message somebody
	// reads an hour later, so the row carries its own expiry rather than every
	// reader inventing one.
	Until time.Time `json:"until,omitempty"`
	// Kind is the event this came from — a print starting, a print ending, a
	// printer that needs a person — and it is a record rather than something
	// this module branches on. JobID is empty for anything that is not one
	// print's transition, which includes the catch-up line.
	Kind      string    `json:"kind,omitempty"`
	JobID     string    `json:"job_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Memory is what this module last knew about one printer's print, and what it
// itself asked that printer to do.
//
// It exists because the printer's state tree drops every /job path the moment a
// print leaves the running state. A machine changing filament publishes BUSY, a hot
// nozzle with a target, and nothing else — no job state, no file, no progress — and
// nothing in the tree says what it is busy with, because BUSY covers heating, mesh
// levelling and calibration as well. A board that read only the tree therefore had
// nothing to put beside the state word, and a blank line where a job used to be
// reads to a person as "still printing", which is the one reading that is not true.
// This row is the module's own record of what it saw, kept across a restart, and
// drawn only while it is young enough to be worth saying.
type Memory struct {
	// DeviceID is the printer this row is about: the host's id, which survives a
	// reconnect, so it is the key.
	DeviceID string `json:"device_id"`
	// File is what the printer was printing, by the name a person reads rather than
	// the path on its own storage, and empty when it never said.
	File string `json:"file,omitempty"`
	// Progress is how far that print had got, in whole percent, and absent when the
	// machine never reported one. It is optional rather than a number because zero
	// is a print at its first layer and not a print with no reading, and a line
	// that could not tell those apart would invent a percentage.
	Progress *float64 `json:"progress,omitempty"`
	// Printing is how long the machine said it had been printing, in seconds, and
	// zero when it never said.
	Printing int64 `json:"printing_seconds,omitempty"`
	// SeenAt is when this module last read that print off the printer. It is what
	// makes the row grow old: a print nobody has seen for half an hour says nothing
	// about the machine in front of you.
	SeenAt time.Time `json:"seen_at,omitempty"`
	// AskedFilament is when this module last answered a dialog on this printer with
	// a button whose label named a filament change. It is this module's own record
	// of its own act rather than a guess about why the machine is busy, which is
	// why it is here and not derived from the state word.
	AskedFilament time.Time `json:"asked_filament,omitempty"`
}

// Document is the whole of this module's own configuration.
type Document struct {
	// SchemaVersion is the version below. It is the one member read before
	// the shape is known.
	SchemaVersion int `json:"schema_version"`

	// Seeded records that the first admin from the settings has been written
	// into People. A settings pane is a migration source once, not an editor.
	Seeded bool `json:"seeded,omitempty"`

	Chats         []Chat         `json:"chats,omitempty"`
	People        []Person       `json:"people,omitempty"`
	Removals      []Removal      `json:"removals,omitempty"`
	Requests      []Request      `json:"requests,omitempty"`
	Views         []View         `json:"views,omitempty"`
	Confirmations []Confirmation `json:"confirmations,omitempty"`
	Alerts        []Alert        `json:"alerts,omitempty"`
	Mutes         []Mute         `json:"mutes,omitempty"`
	Announced     []Announced    `json:"announced,omitempty"`
	// Heard is when this module last heard from each printer. It survives a restart
	// so that a machine already absent when the process starts is not dated from the
	// start: the reducer only knows what it has watched, and "last heard 7m ago" for a
	// printer that left at midnight is exactly the kind of invented freshness this
	// module exists to refuse.
	Heard   []Heard `json:"heard,omitempty"`
	Updates Updates `json:"updates,omitempty"`

	// Outbox is every line written down as news and not yet shown in the message it
	// belongs to. It is what makes a line that never reached a chat survive the
	// process that recorded it, and it is empty on a healthy module.
	Outbox []Outbox `json:"outbox,omitempty"`

	// Memory is what this module last knew about each printer's print, and what it
	// itself asked that printer to do. It is the one record here that describes a
	// machine rather than a person, and it is here so a screen can say what a
	// mid-stage printer is standing between after a restart as well as before one.
	Memory []Memory `json:"memory,omitempty"`

	// Cursor is the bus's resume cursor. An empty one starts at the head of
	// the stream, which is what a first start wants and an old one must not
	// silently become a replay.
	Cursor string `json:"cursor,omitempty"`

	// Seen is when this module last knew the fleet was reconciled. It is the
	// from-bound of the one catch-up read after a lost cursor.
	Seen *time.Time `json:"seen,omitempty"`
}

// ---- chats ---------------------------------------------------------------

// ChatAllowed reports whether a chat is one the bot speaks in.
func (d Document) ChatAllowed(id int64) bool {
	_, ok := d.ChatByID(id)

	return ok
}

// ChatByID returns the chat with that id.
func (d Document) ChatByID(id int64) (Chat, bool) {
	for _, held := range d.Chats {
		if held.ID == id {
			return held, true
		}
	}

	return Chat{}, false
}

// AddChat adds a chat the bot speaks in, refusing one it already holds.
func (d *Document) AddChat(chat Chat) error {
	if d.ChatAllowed(chat.ID) {
		return ErrDuplicateChat
	}

	d.Chats = append(d.Chats, chat)

	return nil
}

// RemoveChat removes a chat, and everything that was kept for it: its board,
// its alert volume and its mutes. A chat added again starts clean rather than
// editing a message it can no longer see.
// SetChatKind records what kind of chat this is: one person talking to the bot, or a group
// reading a board. It is filled in on every later message as well as the first, because the
// first release recorded a chat without its kind and an old row would otherwise stay
// unknown for ever.
func (d *Document) SetChatKind(id int64, kind string) {
	if kind == "" {
		return
	}

	for index := range d.Chats {
		if d.Chats[index].ID == id && d.Chats[index].Kind != kind {
			d.Chats[index].Kind = kind
		}
	}
}

// ChatKind answers what kind of chat this is, and empty for one whose kind was never
// recorded.
func (d Document) ChatKind(id int64) string {
	for _, held := range d.Chats {
		if held.ID == id {
			return held.Kind
		}
	}

	return ""
}

// RemoveChat removes a chat, and everything that was kept for it: its board,
// its alert volume and its mutes. A chat added again starts clean rather than
// editing a message it can no longer see.
func (d *Document) RemoveChat(id int64) error {
	kept := d.Chats[:0]

	found := false

	for _, held := range d.Chats {
		if held.ID == id {
			found = true

			continue
		}

		kept = append(kept, held)
	}

	if !found {
		return ErrNoSuchChat
	}

	d.Chats = kept
	d.dropFor(id)

	return nil
}

// dropFor forgets one chat's view, alert volume, mutes and confirmations.
func (d *Document) dropFor(chatID int64) {
	views := d.Views[:0]
	for _, held := range d.Views {
		if held.ChatID != chatID {
			views = append(views, held)
		}
	}

	d.Views = views

	alerts := d.Alerts[:0]
	for _, held := range d.Alerts {
		if held.ChatID != chatID {
			alerts = append(alerts, held)
		}
	}

	d.Alerts = alerts

	mutes := d.Mutes[:0]
	for _, held := range d.Mutes {
		if held.ChatID != chatID {
			mutes = append(mutes, held)
		}
	}

	d.Mutes = mutes

	confirmed := d.Confirmations[:0]
	for _, held := range d.Confirmations {
		if held.ChatID != chatID {
			confirmed = append(confirmed, held)
		}
	}

	d.Confirmations = confirmed
}

// FarmChats is every chat the bot speaks in.
func (d Document) FarmChats() []int64 {
	out := make([]int64, 0, len(d.Chats))

	for _, chat := range d.Chats {
		out = append(out, chat.ID)
	}

	return out
}

// ---- people --------------------------------------------------------------

// SpeaksIn reports whether this bot may speak in a chat.
//
// Two things make a chat one it speaks in: an admin bound it, or it is the private
// chat of somebody the farm has admitted — a private chat's id is the person's user
// id. Nothing else does. A screen left behind in a member's private chat is a screen,
// not an audience, and a review refused a release that could not tell the two apart.
func (d Document) SpeaksIn(chatID int64) bool {
	if _, bound := d.ChatByID(chatID); bound {
		return true
	}

	return d.Allowed(chatID)
}

// dropPrivateChat forgets everything the module kept for one person's private chat:
// the chat itself, the board message it holds, and any confirmation minted there.
func (d *Document) dropPrivateChat(personID int64) {
	chats := d.Chats[:0]

	for _, chat := range d.Chats {
		if chat.ID != personID {
			chats = append(chats, chat)
		}
	}

	d.Chats = chats
	d.ForgetChatViews(personID)

	confirmed := d.Confirmations[:0]

	for _, held := range d.Confirmations {
		if held.ChatID != personID {
			confirmed = append(confirmed, held)
		}
	}

	d.Confirmations = confirmed
}

// PruneRemoved drops what earlier releases left behind for people who were removed
// before removal cleaned up after itself, and answers how many chats it dropped.
//
// It is idempotent and it skips anybody who has since been let back in: a removal is
// a record, and a record of one is not a standing instruction to keep them out.
func (d *Document) PruneRemoved() int {
	dropped := 0

	for _, removal := range d.Removals {
		if d.Allowed(removal.PersonID) {
			continue
		}

		if _, bound := d.ChatByID(removal.PersonID); bound {
			dropped++
		}

		d.dropPrivateChat(removal.PersonID)
		d.DropOutboxChat(removal.PersonID)
	}

	return dropped
}

// DropOutboxChat forgets every notification still waiting for one chat, and answers
// how many it dropped.
func (d *Document) DropOutboxChat(chatID int64) int {
	kept := d.Outbox[:0]

	for _, held := range d.Outbox {
		if held.ChatID != chatID {
			kept = append(kept, held)
		}
	}

	dropped := len(d.Outbox) - len(kept)
	d.Outbox = kept

	return dropped
}

// PersonByID returns the person with that user id.
func (d Document) PersonByID(id int64) (Person, bool) {
	for _, held := range d.People {
		if held.ID == id {
			return held, true
		}
	}

	return Person{}, false
}

// Allowed reports whether a user id is on the allowlist.
func (d Document) Allowed(id int64) bool {
	_, ok := d.PersonByID(id)

	return ok
}

// IsAdmin reports whether a user id is an admin, on this document and not on
// the state that drew a button.
func (d Document) IsAdmin(id int64) bool {
	person, ok := d.PersonByID(id)

	return ok && person.IsAdmin()
}

// Admins is every admin, in the order they were admitted.
func (d Document) Admins() []Person {
	out := make([]Person, 0, len(d.People))

	for _, held := range d.People {
		if held.IsAdmin() {
			out = append(out, held)
		}
	}

	return out
}

// People is the allowlist in the order people were admitted.
func (d Document) PeopleList() []Person { return append([]Person(nil), d.People...) }

// SetProfile records what Telegram says one person's name and handle are.
//
// It is a fact learned from an update or from getChat and never a decision about who
// somebody is: the numeric id remains the identity, and a name is what a screen calls
// them. A person the allowlist does not hold is refused rather than created — being
// named is not being admitted.
func (d *Document) SetProfile(id int64, name, username string) error {
	for index := range d.People {
		if d.People[index].ID != id {
			continue
		}

		d.People[index].Name = strings.TrimSpace(name)
		d.People[index].Username = strings.TrimSpace(username)

		return nil
	}

	return ErrNoSuchPerson
}

// AddPerson adds a person, refusing one already held and one with no role.
func (d *Document) AddPerson(person Person) error {
	if d.Allowed(person.ID) {
		return ErrDuplicatePerson
	}

	if person.Role == "" {
		person.Role = RoleMember
	}

	if person.Role != RoleAdmin && person.Role != RoleMember {
		return fmt.Errorf("store: %q is not a role", person.Role)
	}

	d.People = append(d.People, person)

	return nil
}

// RemovePerson removes a person, refusing the last admin, and records who did it
// and when.
//
// The refusal is the point: a farm with no admin is one nobody can ever let anybody
// into again, through the bot or through a chat, so the last admin stays until
// somebody else is made one. Removing a member is never blocked by it—that is the
// case a real farm hits most often.
func (d *Document) RemovePerson(id, by int64, at time.Time) error {
	held, ok := d.PersonByID(id)
	if !ok {
		return ErrNoSuchPerson
	}

	if held.IsAdmin() && len(d.Admins()) == 1 {
		return ErrLastAdmin
	}

	kept := d.People[:0]

	for _, person := range d.People {
		if person.ID != id {
			kept = append(kept, person)
		}
	}

	d.People = kept

	// A person who is gone is not waiting at the door either.
	requests := d.Requests[:0]
	for _, request := range d.Requests {
		if request.ID != id {
			requests = append(requests, request)
		}
	}

	d.Requests = requests

	// Who removed whom, and when, is a fact an operator may have to answer for.
	// It is kept bounded and beside the row rather than in a log line, because the
	// module's log is rotated by the host and this is the record.
	// Removing somebody has to stop what they receive, not only what they can do.
	// Their private chat is an audience if an admin bound it, their board is a
	// message that would keep being rewritten, and anything waiting in the outbox
	// would still go out. A review refused a release where removal left all three.
	d.dropPrivateChat(id)
	d.DropOutboxChat(id)

	d.Removals = append(d.Removals, Removal{PersonID: id, RemovedBy: by, At: at.UTC()})

	if len(d.Removals) > MaxRemovals {
		d.Removals = d.Removals[len(d.Removals)-MaxRemovals:]
	}

	return nil
}

// ---- the door ------------------------------------------------------------

// RequestByID returns the request for one user id.
func (d Document) RequestByID(id int64) (Request, bool) {
	for _, held := range d.Requests {
		if held.ID == id {
			return held, true
		}
	}

	return Request{}, false
}

// AddRequest records that somebody asked to be let in, and answers whether this
// is a new request the admins should hear about.
//
// A person already on the allowlist asks for nothing. A request already waiting
// is not a second one. A request that was denied is answered false until the
// denial is older than the request window, so a stranger tapping /start ten
// times rings one doorbell once.
func (d *Document) AddRequest(request Request, at time.Time) (bool, error) {
	if d.Allowed(request.ID) {
		return false, nil
	}

	if held, ok := d.RequestByID(request.ID); ok {
		if held.Pending() && !held.Expired(at) {
			return false, nil
		}

		if held.DeniedAt != nil && at.Sub(*held.DeniedAt) < RequestTTL {
			return false, nil
		}

		if err := d.removeRequest(request.ID); err != nil {
			return false, err
		}
	}

	if len(d.PendingRequests(at)) >= MaxRequests {
		return false, ErrTooManyRequests
	}

	request.RequestedAt = at

	d.Requests = append(d.Requests, request)

	return true, nil
}

// removeRequest drops one request.
func (d *Document) removeRequest(id int64) error {
	kept := d.Requests[:0]

	found := false

	for _, held := range d.Requests {
		if held.ID == id {
			found = true

			continue
		}

		kept = append(kept, held)
	}

	if !found {
		return ErrNoSuchRequest
	}

	d.Requests = kept

	return nil
}

// PendingRequests is every request nobody has answered and that has not
// expired, oldest first.
func (d Document) PendingRequests(at time.Time) []Request {
	out := make([]Request, 0, len(d.Requests))

	for _, held := range d.Requests {
		if held.Pending() && !held.Expired(at) {
			out = append(out, held)
		}
	}

	return out
}

// ApproveRequest writes one request's person into the allowlist and answers the
// person it admitted.
func (d *Document) ApproveRequest(id, by int64, role string, at time.Time) (Person, error) {
	request, ok := d.RequestByID(id)
	if !ok || !request.Pending() {
		return Person{}, ErrNoSuchRequest
	}

	person := Person{
		ID:       request.ID,
		Name:     request.Name,
		Username: request.Username,
		Role:     role,
		AddedBy:  by,
		AddedAt:  at,
	}

	if err := d.AddPerson(person); err != nil && !errors.Is(err, ErrDuplicatePerson) {
		return Person{}, err
	}

	if err := d.removeRequest(id); err != nil {
		return Person{}, err
	}

	return person, nil
}

// DenyRequest records a refusal, keeping the row so the same person is not
// announced again for another day.
func (d *Document) DenyRequest(id, by int64, at time.Time) error {
	for index, held := range d.Requests {
		if held.ID != id {
			continue
		}

		if held.DeniedAt != nil {
			return ErrNoSuchRequest
		}

		moment := at
		d.Requests[index].DeniedAt = &moment
		d.Requests[index].DeniedBy = by

		return nil
	}

	return ErrNoSuchRequest
}

// ExpireRequests drops requests past their window, and the denials past theirs,
// and answers how many were dropped.
func (d *Document) ExpireRequests(at time.Time) int {
	kept := d.Requests[:0]
	dropped := 0

	for _, held := range d.Requests {
		gone := held.Expired(at) && held.Pending()
		stale := held.DeniedAt != nil && at.Sub(*held.DeniedAt) > RequestTTL

		if gone || stale {
			dropped++

			continue
		}

		kept = append(kept, held)
	}

	d.Requests = kept

	return dropped
}

// ---- one message per chat, and one per printer ---------------------------

// ViewFor returns the message a chat holds for one screen's owner: the console when
// device is empty, and that printer's own message when it names one.
func (d Document) ViewFor(chatID int64, device string) (View, bool) {
	for _, held := range d.Views {
		if held.ChatID == chatID && held.Device == device {
			return held, true
		}
	}

	return View{}, false
}

// ViewsFor returns every message one chat holds, the console and its printers.
func (d Document) ViewsFor(chatID int64) []View {
	held := make([]View, 0, 2)

	for _, view := range d.Views {
		if view.ChatID == chatID {
			held = append(held, view)
		}
	}

	return held
}

// ViewForMessage returns the message one id names inside one chat, which is how a
// press finds out which message it came from. A message id is unique per chat and
// not across chats, so both halves are in the question.
func (d Document) ViewForMessage(chatID, messageID int64) (View, bool) {
	for _, held := range d.Views {
		if held.ChatID == chatID && held.MessageID == messageID {
			return held, true
		}
	}

	return View{}, false
}

// SetView records the message one screen's owner lives in, replacing what that owner
// held. A chat's console and each of its printers are separate rows, so setting the
// console's id never touches a printer's message.
func (d *Document) SetView(view View) {
	for index, held := range d.Views {
		if held.ChatID == view.ChatID && held.Device == view.Device {
			d.Views[index] = view

			return
		}
	}

	d.Views = append(d.Views, view)
}

// ForgetChatViews drops every message one chat holds, the console and its printers.
//
// ForgetView drops one message from a chat's record, the console when device is empty
// and that printer's card when it is not.
//
// It is what lets a request for a card post a fresh one: the board remembers the id it
// posts, and forgetting the row is what makes the next paint post rather than edit. The
// message itself is deleted by the caller that asked for it.
func (d *Document) ForgetView(chatID int64, device string) {
	kept := d.Views[:0]

	for _, held := range d.Views {
		if held.ChatID != chatID || held.Device != device {
			kept = append(kept, held)
		}
	}

	d.Views = kept
}

// There is no per-message forget: a message a person deleted is not forgotten and
// reposted, which is what the board does when an edit is refused because the message
// is gone. A chat that stops being one this bot speaks in is the case this is for.
func (d *Document) ForgetChatViews(chatID int64) {
	kept := d.Views[:0]

	for _, held := range d.Views {
		if held.ChatID != chatID {
			kept = append(kept, held)
		}
	}

	d.Views = kept
}

// ---- confirmations -------------------------------------------------------

// AddConfirmation records one pending destructive action, dropping every
// confirmation that has expired first, and answering the nonce it stored.
func (d *Document) AddConfirmation(confirmation Confirmation, at time.Time) (string, error) {
	d.DropExpiredConfirmations(at)

	if len(d.Confirmations) >= MaxConfirmations {
		d.Confirmations = d.Confirmations[1:]
	}

	if confirmation.Nonce == "" {
		nonce, err := Nonce()
		if err != nil {
			return "", err
		}

		confirmation.Nonce = nonce
	}

	confirmation.IssuedAt = at

	d.Confirmations = append(d.Confirmations, confirmation)

	return confirmation.Nonce, nil
}

// ConfirmationByNonce returns the confirmation a button carries.
func (d Document) ConfirmationByNonce(nonce string) (Confirmation, bool) {
	for _, held := range d.Confirmations {
		if held.Nonce == nonce {
			return held, true
		}
	}

	return Confirmation{}, false
}

// DropConfirmation removes one nonce, whether or not it was used.
func (d *Document) DropConfirmation(nonce string) {
	kept := d.Confirmations[:0]

	for _, held := range d.Confirmations {
		if held.Nonce != nonce {
			kept = append(kept, held)
		}
	}

	d.Confirmations = kept
}

// DropExpiredConfirmations drops every nonce past its window, and answers how
// many went.
func (d *Document) DropExpiredConfirmations(at time.Time) int {
	kept := d.Confirmations[:0]
	dropped := 0

	for _, held := range d.Confirmations {
		if held.Expired(at) {
			dropped++

			continue
		}

		kept = append(kept, held)
	}

	d.Confirmations = kept

	return dropped
}

// ---- alerts and mutes ----------------------------------------------------

// Volume is one chat's alert volume, and the default when it holds none.
func (d Document) Volume(chatID int64) string {
	for _, held := range d.Alerts {
		if held.ChatID == chatID {
			if ValidVolume(held.Volume) {
				return held.Volume
			}

			return VolumeAll
		}
	}

	return VolumeAll
}

// SetVolume records one chat's alert volume.
func (d *Document) SetVolume(chatID int64, volume string) error {
	if !ValidVolume(volume) {
		return ErrUnknownVolume
	}

	for index, held := range d.Alerts {
		if held.ChatID == chatID {
			d.Alerts[index].Volume = volume

			return nil
		}
	}

	d.Alerts = append(d.Alerts, Alert{ChatID: chatID, Volume: volume})

	return nil
}

// Muted reports whether a chat has muted one printer.
func (d Document) Muted(chatID int64, deviceID string) bool {
	for _, held := range d.Mutes {
		if held.ChatID == chatID && held.DeviceID == deviceID {
			return true
		}
	}

	return false
}

// Mute adds one printer to a chat's mutes, refusing nothing: muting twice is
// one mute.
func (d *Document) Mute(chatID int64, deviceID string, at time.Time) {
	if d.Muted(chatID, deviceID) {
		return
	}

	d.Mutes = append(d.Mutes, Mute{ChatID: chatID, DeviceID: deviceID, At: at})
}

// Unmute removes one printer from a chat's mutes.
func (d *Document) Unmute(chatID int64, deviceID string) {
	kept := d.Mutes[:0]

	for _, held := range d.Mutes {
		if held.ChatID != chatID || held.DeviceID != deviceID {
			kept = append(kept, held)
		}
	}

	d.Mutes = kept
}

// ---- what each printer was printing --------------------------------------

// MemoryFor answers what this module remembers about one printer.
func (d Document) MemoryFor(deviceID string) (Memory, bool) {
	index := d.memoryIndex(deviceID)
	if index < 0 {
		return Memory{}, false
	}

	return d.Memory[index], true
}

// SetMemory replaces every row this module remembers, and holds the list to its
// bound by dropping the rows seen longest ago — those are the ones a screen would
// refuse to draw anyway.
func (d *Document) SetMemory(rows []Memory) {
	kept := append([]Memory(nil), rows...)

	if len(kept) > MaxMemory {
		kept = kept[len(kept)-MaxMemory:]
	}

	d.Memory = kept
}

// NoteFilamentAsked records that this module answered a dialog on one printer with
// a button that named a filament change, and starts a row for a printer it has
// remembered nothing else about: a machine in a change nobody has yet seen printing
// is exactly the one whose line needs the module's own word beside it.
func (d *Document) NoteFilamentAsked(deviceID string, at time.Time) {
	if index := d.memoryIndex(deviceID); index >= 0 {
		d.Memory[index].AskedFilament = at.UTC()

		return
	}

	d.SetMemory(append(d.Memory, Memory{DeviceID: deviceID, AskedFilament: at.UTC()}))
}

// memoryIndex is one printer's row in the list, or -1 for one it does not hold.
func (d Document) memoryIndex(deviceID string) int {
	for index, row := range d.Memory {
		if row.DeviceID == deviceID {
			return index
		}
	}

	return -1
}

// ---- what has already been said -----------------------------------------

// WasAnnounced reports whether this module has already told somebody about one
// print's transition. It is the dedupe a resumed stream needs.
func (d Document) WasAnnounced(deviceID, jobID, kind string) bool {
	for _, held := range d.Announced {
		if held.DeviceID == deviceID && held.JobID == jobID && held.Kind == kind {
			return true
		}
	}

	return false
}

// MarkAnnounced records one announced transition, keeping the list bounded so a
// farm that prints for a year does not grow a document without end.
func (d *Document) MarkAnnounced(entry Announced, at time.Time) {
	if d.WasAnnounced(entry.DeviceID, entry.JobID, entry.Kind) {
		return
	}

	entry.At = at

	d.Announced = append(d.Announced, entry)

	if len(d.Announced) > MaxAnnounced {
		d.Announced = d.Announced[len(d.Announced)-MaxAnnounced:]
	}
}

// ---- what has not been said yet -------------------------------------------

// LinesFor answers the lines written down for one printer's message that are still
// news at one moment, oldest first.
//
// It is what a paint draws above the card. A row past its own Until is not returned:
// the window a line is held for belongs to the row, so a restart cannot lengthen it
// and no reader has to invent one. A row for another printer, or for another chat, is
// somebody else's.
func (d Document) LinesFor(chatID int64, deviceID string, at time.Time) []Outbox {
	held := make([]Outbox, 0, 2)

	for _, entry := range d.Outbox {
		if entry.ChatID != chatID || entry.DeviceID != deviceID {
			continue
		}

		if !entry.Until.IsZero() && !at.Before(entry.Until) {
			continue
		}

		held = append(held, entry)
	}

	return held
}

// AddOutbox records one notification that has been written down and not
// delivered, dropping the oldest when the list is at its bound.
//
// Dropping the oldest is the right loss and not a silent one: it is the message
// that has waited longest, so it is the one the resume window would throw away
// at the next start. The bound exists because a bot that cannot reach Telegram
// must not grow this file without end.
func (d *Document) AddOutbox(entry Outbox) {
	if len(d.Outbox) >= MaxOutbox {
		d.Outbox = d.Outbox[1:]
	}

	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}

	d.Outbox = append(d.Outbox, entry)
}

// DropOutbox forgets one row, which is what a send that returned nil earns. It
// reports whether the row was there: an id this document does not hold is a
// message delivered by another process or already dropped as too old, and
// neither one is an error.
func (d *Document) DropOutbox(id string) bool {
	kept := d.Outbox[:0]
	found := false

	for _, held := range d.Outbox {
		if held.ID == id {
			found = true

			continue
		}

		kept = append(kept, held)
	}

	d.Outbox = kept

	return found
}

// OutboxFor returns one row by id.
func (d Document) OutboxFor(id string) (Outbox, bool) {
	for _, held := range d.Outbox {
		if held.ID == id {
			return held, true
		}
	}

	return Outbox{}, false
}

// ---- the document itself -------------------------------------------------

// clone copies the document deeply enough that a caller cannot change the one
// this store answers from.
func (d Document) clone() Document {
	held := d
	held.Chats = append([]Chat(nil), d.Chats...)
	held.People = append([]Person(nil), d.People...)
	held.Removals = append([]Removal(nil), d.Removals...)
	held.Views = append([]View(nil), d.Views...)
	held.Confirmations = append([]Confirmation(nil), d.Confirmations...)
	held.Alerts = append([]Alert(nil), d.Alerts...)
	held.Mutes = append([]Mute(nil), d.Mutes...)
	held.Announced = append([]Announced(nil), d.Announced...)
	held.Outbox = append([]Outbox(nil), d.Outbox...)

	held.Memory = make([]Memory, len(d.Memory))
	for index, row := range d.Memory {
		held.Memory[index] = row
		held.Memory[index].Progress = copyNumber(row.Progress)
	}

	held.Requests = make([]Request, len(d.Requests))
	for index, request := range d.Requests {
		held.Requests[index] = request
		held.Requests[index].DeniedAt = copyTime(request.DeniedAt)
	}

	if d.Seen != nil {
		seen := *d.Seen
		held.Seen = &seen
	}

	return held
}

// copyTime copies one optional moment.
func copyTime(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}

	held := *at

	return &held
}

// copyNumber copies one optional number, so a caller holding a cloned document
// cannot change the document this store answers from through the pointer.
func copyNumber(value *float64) *float64 {
	if value == nil {
		return nil
	}

	held := *value

	return &held
}

// upgrade is one step of the version ladder: a document at version N in, the
// same document at version N+1 out.
//
// Each step writes that version's own shape and not the current struct. A step
// written against today's struct refuses its own input the moment a field is
// added, which is a migration that breaks in the release after the one it was
// written for.
type upgrade func(raw []byte) ([]byte, error)

// upgrades is the ladder, keyed by the version it steps from. It is applied in
// order, so a version 0 document reaches Version by stepping through every
// version rather than jumping.
//
//nolint:gochecknoglobals // a closed table read at load, never written.
var upgrades = map[int]upgrade{
	// Version 0 is the same document with schema_version absent — what a
	// document written before the member existed looks like, and what an empty
	// file is. The step stamps the version and changes nothing else.
	0: func(raw []byte) ([]byte, error) {
		held, err := objectOf(raw)
		if err != nil {
			return nil, err
		}

		held["schema_version"] = json.RawMessage("1")

		return json.Marshal(held)
	},
	// Version 1 bound chats with a one-time pairing code, and kept each chat's
	// board under {chat_id, message_id}. The door is now an admin's approval, so
	// the code is dropped rather than carried — a code nobody can use is a
	// credential in a file — and the board moved into the view, so its id is
	// dropped too and repainted on the chat's next screen.
	//
	// The chats survive, in version 2's own shape: their label becomes the title,
	// because it was the operator's word for the chat and nothing else knows it.
	1: func(raw []byte) ([]byte, error) {
		var held struct {
			Chats []struct {
				ID    int64  `json:"id"`
				Label string `json:"label"`
			} `json:"chats"`
			People  []Person   `json:"people"`
			Alerts  []Alert    `json:"alerts"`
			Mutes   []Mute     `json:"mutes"`
			Updates *Updates   `json:"updates"`
			Seen    *time.Time `json:"seen"`
		}

		if err := json.Unmarshal(raw, &held); err != nil {
			return nil, &CorruptError{Reason: "the version 1 document does not parse", Err: err}
		}

		next := Document{
			SchemaVersion: 2,
			People:        held.People,
			Alerts:        held.Alerts,
			Mutes:         held.Mutes,
			Seen:          held.Seen,
		}

		if held.Updates != nil {
			next.Updates = *held.Updates
		}

		for _, chat := range held.Chats {
			next.Chats = append(next.Chats, Chat{ID: chat.ID, Title: chat.Label})
		}

		return json.Marshal(next)
	},
	// Version 3 adds the outbox: the notifications written down and not yet
	// delivered, so a restart replays them instead of losing them. The step
	// writes the empty list and the new version and changes nothing else, so
	// every member a version 2 document carries — people, chats, views, what was
	// announced, the requests, the confirmations, the mutes, the volumes, the
	// offsets, the cursor — passes through as it was written.
	2: func(raw []byte) ([]byte, error) {
		held, err := objectOf(raw)
		if err != nil {
			return nil, err
		}

		held["schema_version"] = json.RawMessage("3")
		held["outbox"] = json.RawMessage("[]")

		return json.Marshal(held)
	},
	// Version 4 adds the memory: what each printer was last seen printing, and what
	// this module itself asked it to do. The step writes the empty list and the new
	// version and changes nothing else, so every member a version 3 document carries
	// — people, chats, views, the outbox, what was announced, the requests, the
	// confirmations, the mutes, the volumes, the offsets, the cursor — passes
	// through as it was written. An empty memory is honest: a module that has just
	// been upgraded has not seen any of its printers printing yet, and a line that
	// claimed otherwise would be inventing a job.
	3: func(raw []byte) ([]byte, error) {
		held, err := objectOf(raw)
		if err != nil {
			return nil, err
		}

		held["schema_version"] = json.RawMessage("4")
		held["memory"] = json.RawMessage("[]")

		return json.Marshal(held)
	},
	// Version 5 adds the printer and the expiry to a row of the outbox, because a
	// notification stopped being a message of its own and became a line inside that
	// printer's message. The step empties the outbox rather than carrying it: a row
	// a version 4 document holds names no printer, so there is no message to put it
	// in, and inventing one would be this release putting a week-old print into the
	// card of a machine that is now printing something else. What that costs is
	// stated: a line written down but never delivered by 0.2.x is dropped at the
	// upgrade instead of arriving after it. Every other member — people, chats,
	// views, what was announced, the requests, the confirmations, the mutes, the
	// volumes, the memory, the offsets, the cursor — passes through as written.
	// Views need no step: Device was already the field a card recorded, so an
	// existing row is read as the message of the printer it names, and a row with no
	// device is read as the console.
	// Version 6 adds when each printer was last heard from. The step writes the empty
	// list and changes nothing else, so every member a version 5 document carries
	// passes through as written. An empty list means the module has no memory of
	// hearing any printer yet, which is honest for a document written by a release
	// that never recorded one.
	5: func(raw []byte) ([]byte, error) {
		held, err := objectOf(raw)
		if err != nil {
			return nil, err
		}

		held["schema_version"] = json.RawMessage("6")
		held["heard"] = json.RawMessage("[]")

		return json.Marshal(held)
	},
	4: func(raw []byte) ([]byte, error) {
		held, err := objectOf(raw)
		if err != nil {
			return nil, err
		}

		held["schema_version"] = json.RawMessage("5")
		held["outbox"] = json.RawMessage("[]")

		return json.Marshal(held)
	},
}

// objectOf reads a document as its top-level members, for a step that changes
// one member and leaves the rest as written.
func objectOf(raw []byte) (map[string]json.RawMessage, error) {
	var held map[string]json.RawMessage

	if err := json.Unmarshal(raw, &held); err != nil {
		return nil, &CorruptError{Reason: "it does not parse as a JSON object", Err: err}
	}

	return held, nil
}

// Decode reads one document, stepping it to Version and refusing a newer one by
// name.
func Decode(raw []byte) (Document, error) {
	trimmed := bytes.TrimSpace(raw)

	// An empty file is an empty document at the current version, not a version
	// 0 document: nothing was ever written.
	if len(trimmed) == 0 {
		return Document{SchemaVersion: Version}, nil
	}

	probe, err := objectOf(trimmed)
	if err != nil {
		return Document{}, err
	}

	version := 0

	if held, ok := probe["schema_version"]; ok {
		if err := json.Unmarshal(held, &version); err != nil {
			return Document{}, &CorruptError{Reason: "schema_version is not a whole number", Err: err}
		}
	}

	if version < 0 {
		return Document{}, &CorruptError{Reason: fmt.Sprintf("schema_version is %d", version)}
	}

	if version > Version {
		return Document{}, &NewerError{Found: version, This: Version}
	}

	for current := version; current < Version; current++ {
		step, ok := upgrades[current]
		if !ok {
			return Document{}, &CorruptError{
				Reason: fmt.Sprintf("there is no upgrade from schema version %d", current),
			}
		}

		next, err := step(trimmed)
		if err != nil {
			return Document{}, err
		}

		trimmed = next
	}

	var held Document

	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&held); err != nil {
		return Document{}, &CorruptError{Reason: "it carries a key this release does not know", Err: err}
	}

	held.SchemaVersion = Version

	return held, nil
}

// Load reads one document from a path. A missing file is an empty document.
func Load(path string) (Document, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Document{SchemaVersion: Version}, nil
	}

	if err != nil {
		return Document{}, fmt.Errorf("store: read %s: %w", path, err)
	}

	return Decode(raw)
}

// Store is the document as this process holds it, and the file it is written
// to. Every method is safe to call from any goroutine.
type Store struct {
	mu   sync.Mutex
	path string
	doc  Document
}

// Open reads the store in a granted directory. An empty directory is
// ErrNoDirectory: a module with no grant is a real deployment, and it runs
// without a store rather than failing to start.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, ErrNoDirectory
	}

	path := filepath.Join(dir, FileName)

	doc, err := Load(path)
	if err != nil {
		return nil, err
	}

	return &Store{path: path, doc: doc}, nil
}

// Path is the document's file, for a status answer and a log line.
func (s *Store) Path() string { return s.path }

// Doc is a copy of the document this process answers from.
func (s *Store) Doc() Document {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.doc.clone()
}

// Update applies one change to a copy of the document, writes it, and only then
// makes it the document this process answers from.
//
// A change that returns an error changes nothing. A write that fails leaves
// both the file and the running document as they were, so a route that reports
// a failure has failed.
func (s *Store) Update(change func(*Document) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.doc.clone()
	if err := change(&next); err != nil {
		return err
	}

	next.SchemaVersion = Version

	// Store first.
	if err := s.write(next); err != nil {
		return err
	}

	// Running set second.
	s.doc = next

	return nil
}

// write replaces the document with one write and one rename.
func (s *Store) write(doc Document) error {
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("store: encode the document: %w", err)
	}

	raw = append(raw, '\n')

	dir := filepath.Dir(s.path)

	tmp, err := os.CreateTemp(dir, ".document-*.json")
	if err != nil {
		return fmt.Errorf("store: write beside %s: %w", s.path, err)
	}

	name := tmp.Name()

	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}

	if err = tmp.Chmod(0o600); err != nil {
		cleanup()

		return fmt.Errorf("store: set the mode on %s: %w", name, err)
	}

	if _, err = tmp.Write(raw); err != nil {
		cleanup()

		return fmt.Errorf("store: write %s: %w", name, err)
	}

	// The bytes reaching the disk before the rename is what makes the rename
	// atomic in the sense that matters: a reader either sees the old document
	// or a complete new one.
	if err = tmp.Sync(); err != nil {
		cleanup()

		return fmt.Errorf("store: flush %s: %w", name, err)
	}

	if err = tmp.Close(); err != nil {
		_ = os.Remove(name)

		return fmt.Errorf("store: close %s: %w", name, err)
	}

	if err = os.Rename(name, s.path); err != nil {
		_ = os.Remove(name)

		return fmt.Errorf("store: replace %s: %w", s.path, err)
	}

	return nil
}

// The offsets interface internal/bot reads the long poll's place through, so
// that a module with no store can still poll and say what it is losing.

// NextOffset is the offset the long poll asks for.
func (s *Store) NextOffset() int64 { return s.Doc().Updates.Next }

// LastHandled is the highest update id this module finished handling.
func (s *Store) LastHandled() int64 { return s.Doc().Updates.Last }

// SetOffset records where the long poll has reached.
func (s *Store) SetOffset(next, handled int64) error {
	return s.Update(func(doc *Document) error {
		doc.Updates = Updates{Next: next, Last: handled}

		return nil
	})
}

// Cursor is the bus's resume cursor: where the durable event stream has reached.
func (s *Store) Cursor() string { return s.Doc().Cursor }

// SetCursor records where the durable event stream has reached, so a restart
// resumes rather than replaying.
func (s *Store) SetCursor(cursor string) error {
	return s.Update(func(doc *Document) error {
		doc.Cursor = cursor

		return nil
	})
}

// WasAnnounced reports whether one print's transition has already been told to
// somebody. It is the dedupe a resumed stream and a doubled window both need.
func (s *Store) WasAnnounced(deviceID, jobID, kind string) bool {
	if jobID == "" {
		return false
	}

	return s.Doc().WasAnnounced(deviceID, jobID, kind)
}

// NoteAnnounced records one announced transition.
func (s *Store) NoteAnnounced(deviceID, jobID, kind string) error {
	if jobID == "" {
		return nil
	}

	at := time.Now().UTC()

	return s.Update(func(doc *Document) error {
		doc.MarkAnnounced(Announced{DeviceID: deviceID, JobID: jobID, Kind: kind}, at)

		return nil
	})
}

// KeepOutbox writes one line that has not been shown yet, and answers the id it was
// given. An entry with no id is given a nonce here, which is the one piece of the row
// that has to be unique for the removal to name the right row.
func (s *Store) KeepOutbox(entry Outbox) (string, error) {
	if entry.ID == "" {
		id, err := Nonce()
		if err != nil {
			return "", err
		}

		entry.ID = id
	}

	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}

	if err := s.Update(func(doc *Document) error {
		doc.AddOutbox(entry)

		return nil
	}); err != nil {
		return "", err
	}

	return entry.ID, nil
}

// DropOutbox forgets one row, after the edit that carried it returned nil.
func (s *Store) DropOutbox(id string) error {
	return s.Update(func(doc *Document) error {
		doc.DropOutbox(id)

		return nil
	})
}

// DropOutboxRows forgets several rows in one write.
//
// It is what a paint earns when it carried more than one line: a print that started and
// ended inside one repaint interval is two rows above one card, and two writes of the
// whole document to remove them is a cost the store should not pay for a message it
// has already sent.
func (s *Store) DropOutboxRows(ids []string) error {
	if len(ids) == 0 {
		return nil
	}

	return s.Update(func(doc *Document) error {
		for _, id := range ids {
			doc.DropOutbox(id)
		}

		return nil
	})
}

// SeenAt is the moment this module last knew the fleet was reconciled. It is the
// from-bound of the one catch-up read a lost cursor earns.
func (s *Store) SeenAt() time.Time {
	doc := s.Doc()
	if doc.Seen == nil {
		return time.Time{}
	}

	return *doc.Seen
}

// SetSeen records that moment.
func (s *Store) SetSeen(at time.Time) error {
	moment := at.UTC()

	return s.Update(func(doc *Document) error {
		doc.Seen = &moment

		return nil
	})
}

// nonceAlphabet is base32 without padding, lower case: eight characters a
// person never reads and a button carries.
//
//nolint:gochecknoglobals // a closed alphabet, read and never written.
var nonceAlphabet = base32.NewEncoding("abcdefghijkmnpqrstuvwxyz23456789").WithPadding(base32.NoPadding)

// Nonce makes one short random token for a confirmation button.
func Nonce() (string, error) {
	raw := make([]byte, 8)

	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("store: make a nonce: %w", err)
	}

	return strings.ToLower(nonceAlphabet.EncodeToString(raw)), nil
}

// HeardAt is when this module last heard from a printer, and false for one it has no
// record of hearing.
func (d Document) HeardAt(deviceID string) (time.Time, bool) {
	for _, held := range d.Heard {
		if held.DeviceID == deviceID {
			return held.At, !held.At.IsZero()
		}
	}

	return time.Time{}, false
}

// NoteHeard writes down that this module heard from a printer at a moment. It keeps the
// newest moment and never moves one backwards: a read that arrives late is not evidence
// that the printer spoke earlier than the last time it spoke.
func (d *Document) NoteHeard(deviceID string, at time.Time) error {
	if deviceID == "" || at.IsZero() {
		return nil
	}

	for index := range d.Heard {
		if d.Heard[index].DeviceID != deviceID {
			continue
		}

		if at.After(d.Heard[index].At) {
			d.Heard[index].At = at.UTC()
		}

		return nil
	}

	if len(d.Heard) >= MaxMemory {
		return fmt.Errorf("%w: %d printers are already remembered", ErrTooManyHeard, MaxMemory)
	}

	d.Heard = append(d.Heard, Heard{DeviceID: deviceID, At: at.UTC()})

	return nil
}

// LastToldQuiet is when this module last told the chats that a printer had stopped
// reporting, and false for one it has never told them about.
func (d Document) LastToldQuiet(deviceID string) (time.Time, bool) {
	newest := time.Time{}
	found := false

	for _, held := range d.Announced {
		if held.DeviceID != deviceID || held.Kind != KindQuiet {
			continue
		}

		if !found || held.At.After(newest) {
			newest = held.At
			found = true
		}
	}

	return newest, found
}

// MarkToldQuiet records that the chats were told a printer is not reporting, keeping one
// row per printer: the row moves forward and the ledger does not grow a row per wobble.
func (d *Document) MarkToldQuiet(deviceID string, at time.Time) {
	if deviceID == "" || at.IsZero() {
		return
	}

	for index := range d.Announced {
		if d.Announced[index].DeviceID == deviceID && d.Announced[index].Kind == KindQuiet {
			d.Announced[index].At = at.UTC()

			return
		}
	}

	d.Announced = append(d.Announced, Announced{DeviceID: deviceID, Kind: KindQuiet, At: at.UTC()})

	if len(d.Announced) > MaxAnnounced {
		d.Announced = d.Announced[len(d.Announced)-MaxAnnounced:]
	}
}

// QuietDue reports whether a printer that has stopped reporting may be told to the chats
// again: true for one nobody has been told about inside the window.
//
// A printer that wobbles on and off is one machine with one problem, and a line per
// wobble is the noise that teaches a person to ignore the bot. Eight hours is long enough
// that a flapping machine is mentioned at most three times a day and short enough that a
// machine still away tomorrow morning is mentioned again.
func (d Document) QuietDue(deviceID string, at time.Time, window time.Duration) bool {
	if deviceID == "" {
		return false
	}

	told, known := d.LastToldQuiet(deviceID)
	if !known {
		return true
	}

	return at.Sub(told) >= window
}

// The other half: a printer answering again closes the absence that was mentioned.

// LastToldBack is when this module last told the chats that a printer was reporting again.
func (d Document) LastToldBack(deviceID string) (time.Time, bool) {
	return d.lastTold(deviceID, KindBack)
}

// lastTold is the newest moment one printer's kind was mentioned.
func (d Document) lastTold(deviceID, kind string) (time.Time, bool) {
	newest := time.Time{}
	found := false

	for _, held := range d.Announced {
		if held.DeviceID != deviceID || held.Kind != kind {
			continue
		}

		if !found || held.At.After(newest) {
			newest = held.At
			found = true
		}
	}

	return newest, found
}

// BackDue reports whether a printer that was away may be told to the chats that it is
// answering again. The rule mirrors the departure: once per eight hours, whatever the machine
// does in between.
//
// It does not require that the departure was announced. A printer that was already away when
// the module started has no departure line to close, and a person who power-cycled the
// machine still wants to be told it came back.
func (d Document) BackDue(deviceID string, at time.Time, window time.Duration) bool {
	if deviceID == "" {
		return false
	}

	told, known := d.lastTold(deviceID, KindBack)
	if !known {
		return true
	}

	return at.Sub(told) >= window
}

// MarkToldBack records that the chats were told a printer is reporting again.
func (d *Document) MarkToldBack(deviceID string, at time.Time) {
	d.markTold(deviceID, KindBack, at)
}

// markTold moves one printer's row forward for a kind, or adds it, keeping the ledger to one
// row per printer and kind rather than a row per wobble.
func (d *Document) markTold(deviceID, kind string, at time.Time) {
	if deviceID == "" || at.IsZero() {
		return
	}

	for index := range d.Announced {
		if d.Announced[index].DeviceID == deviceID && d.Announced[index].Kind == kind {
			d.Announced[index].At = at.UTC()

			return
		}
	}

	d.Announced = append(d.Announced, Announced{DeviceID: deviceID, Kind: kind, At: at.UTC()})

	if len(d.Announced) > MaxAnnounced {
		d.Announced = d.Announced[len(d.Announced)-MaxAnnounced:]
	}
}
