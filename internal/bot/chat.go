// Package bot is the conversation: who may talk to the bot, what a command is,
// what a button does, and the messages a chat holds.
//
// # Two roles, and no more
//
// The bot lives in a group chat with the staff. An ADMIN may admit and remove
// people; a MEMBER controls every printer the module was granted. There is no
// per-printer and no per-action permission, by the operator's decision of
// 2026-11-27, and this package does not invent one.
//
// Identity is the numeric user id Telegram gives a person, and nothing else. A
// username changes and is not unique over time, so authorising on one is a door
// that opens for whoever takes the name.
//
// # One console, one message per printer
//
// A command — /start, the fleet, the prints that ended, the alerts, the people, the help —
// is answered in the chat's console. A printer's card lives in that printer's own message,
// posted the first time the chat saw the printer, pinned so it stays at the top, and edited
// from then on as the machine moves. "Back" is a button rather than scrolling.
//
// A one-to-one chat is a conversation and a group is a board: the console is posted fresh in
// the first and edited in the second, and the news is a message in the first and a line above
// the card in the second. Telegram announces a message and not an edit, which is the whole
// reason for the split. `docs/messages.md` is the model; Chat.Fresh and Board.NewsAsMessage are
// the two switches, and a chat's recorded kind is what sets them.
//
// # The guard is read, not encoded
//
// Whether a printer takes pause_print in the state it is in is the host's answer,
// and it is published as data: the device-state vocabulary lists the verbs each
// state accepts. This package holds a capture of that table as data
// (device-states.json) and asks connectorapi.StateSet, the SDK's own decision
// function, rather than writing an if-statement about PRINTING. A device that
// does not declare the verb never gets the button either.
package bot

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"strings"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// The capability verbs this bot sends. They are the platform's qualified
// spellings, which is what a command carries.
const (
	// VerbPause pauses a print. The host's guard accepts it in PRINTING only.
	VerbPause = "core.command.pause_print"
	// VerbResume resumes a paused print. The guard accepts it in PAUSED only.
	VerbResume = "core.command.resume_print"
	// VerbStop stops a print and loses whatever is on the bed. The guard accepts
	// it in PRINTING, PAUSED and ATTENTION.
	VerbStop = "core.command.stop_print"
	// VerbReset resets a printer: the way out of a firmware that has stopped
	// listening. No state table this build holds carries it, and the platform
	// advertises it as core.command.reset_printer, so the card offers it on this
	// module's own reading of a wedged machine rather than on the guard.
	VerbReset = "core.command.reset_printer"
	// VerbDialogAction answers the question the machine is asking, by the button
	// the person pressed and the dialog it belongs to. It is the one verb that
	// takes arguments, and the device declares it as
	// core.command.dialog_action with #button and #dialog_id.
	VerbDialogAction = "core.command.dialog_action"
)

// Printers is the fleet as a handler sees it.
//
// Every read here is one host call, and every one of them is made on the send
// queue's goroutine rather than the poll's: a handler that waited on a printer
// would hold up the next update.
type Printers interface {
	// Snapshots is every printer with its reading and that reading's age.
	Snapshots() []printer.Snapshot
	// Record is one printer's live record: its state word, its declared
	// capabilities and its driver.
	Record(ctx context.Context, id string) (deviceapi.Device, error)
	// Jobs is the print on the bed and the one before it.
	Jobs(ctx context.Context, id string) (deviceapi.Jobs, error)
	// History is the prints that have ended, newest first.
	History(ctx context.Context, limit int) ([]deviceapi.Job, error)
	// Command sends one capability verb to one printer.
	Command(ctx context.Context, id, verb string) (deviceapi.Result, error)
	// CommandWith sends one capability verb with the arguments it carries. A
	// dialog action is the only verb in this build that takes any: the button the
	// machine offered and the dialog it belongs to, both as text, because that is
	// how the capability declares them (#button and #dialog_id).
	CommandWith(ctx context.Context, id, verb string, args map[string]string) (deviceapi.Result, error)
}

// Queue is what a handler hands a message to. *telegram.Queue satisfies it.
//
// Enqueue rather than Send, because every screen is "edit the message this chat
// holds, or post one and remember its id" — a job that needs the answer and a
// decision between two calls, which is a closure rather than a method.
type Queue interface {
	Enqueue(chatID int64, job telegram.Job) error
	// EnqueueCoalesced queues a job a newer one may replace, which is what keeps a
	// chat from accumulating repaints it will never send.
	EnqueueCoalesced(chatID int64, key string, job telegram.Job) error
}

// Sender is the Telegram client as a handler sees it. *telegram.Client satisfies
// it.
type Sender interface {
	SendMessage(ctx context.Context, params telegram.SendMessageParams) (telegram.Message, error)
	EditMessageText(ctx context.Context, params telegram.EditMessageTextParams) (telegram.Message, error)
	AnswerCallbackQuery(ctx context.Context, params telegram.AnswerCallbackQueryParams) error
	DeleteMessage(ctx context.Context, chatID, messageID int64) error
	ClearButtons(ctx context.Context, chatID, messageID int64) error
	// PinMessage holds one message at the top of its chat. A refusal is not a
	// failure of the paint: the module logs it once and carries on.
	PinMessage(ctx context.Context, chatID, messageID int64) error
}

// Chat is one message being answered: what was said, where, by whom, and
// everything a handler needs to answer it without reaching for a global.
type Chat struct {
	// ChatID is the chat to answer in, MessageID the message that asked, and
	// User the person who typed it. User.ID is the only identity this bot
	// authorises on.
	ChatID    int64
	MessageID int64
	User      telegram.User

	// Args is the words after the command.
	Args []string

	// Person is who typed it, as the allowlist holds them. It is read before the
	// handler runs and is never re-read here: an admin action re-checks the
	// store at the moment it acts.
	Person store.Person

	// FarmName is what the settings call this farm.
	FarmName string

	// Farm is the readings, Queue is where a screen goes, Client is the one call
	// a handler makes directly: answering a button press, which must happen
	// within seconds and cannot wait behind a chat's message rate limit.
	Farm   Printers
	Queue  Queue
	Client Sender
	Guard  *Guard
	Board  *Board
	Door   *Door

	// Profiles fills in what the store does not know about a person's name and
	// handle, and may be nil: a screen then shows what the store holds, which is the
	// id until somebody learns better.
	Profiles *Profile

	// Pendings remembers which printer a message in this chat was turned into a
	// dialog confirmation for, so Cancel can put the question back. It may be nil: a
	// handler built without it then says nothing can be restored rather than guessing
	// at a printer.
	Pendings *Pendings

	// Control answers whether this module may operate a printer, and may be nil:
	// a handler then offers what the guard accepts, which is what this build did
	// before the question existed. When it is here, a card whose printer this
	// module may not operate shows no verbs at all.
	Control *Control

	// Outstanding is what this process remembers about the verbs it has sent and the
	// readings it took around them, and may be nil: a handler then draws cards with
	// no wait on them and offers no Reset, which is exactly what a process that has
	// just started knows. It is the same memory the repainter reads, so a card and the
	// wait behind it cannot disagree.
	Outstanding *Outstanding

	// Store is the module's own document, and may be nil on an instance the
	// operator granted no writable directory.
	Store *store.Store

	// Now is when the message was handled, so one screen is built from one
	// moment rather than from a clock read per printer.
	Now time.Time

	// Fresh answers with a new message where the console would otherwise be edited, and
	// removes the console it replaces. It is set for a command typed into a one-to-one
	// chat and nowhere else: an edit lands on a message the person is not looking at, and
	// Telegram says nothing when it changes. A group keeps the edit, because the console
	// there is a board everybody reads in place.
	Fresh bool

	// Logf writes one line to the host's log.
	Logf func(format string, args ...any)
}

// Say posts a plain message into this chat. It is for a refusal and an
// acknowledgement, never for a screen: a screen is an edit of the board.
func (c *Chat) Say(text string) error {
	return c.Queue.Enqueue(c.ChatID, func(ctx context.Context) (telegram.Message, error) {
		return c.Client.SendMessage(ctx, telegram.SendMessageParams{ChatID: c.ChatID, Text: text})
	})
}

// Sayf is Say with a format.
func (c *Chat) Sayf(format string, args ...any) error { return c.Say(fmt.Sprintf(format, args...)) }

// Paint answers with one screen, in the message it belongs to.
//
// A screen about a printer — its card, a confirmation of a verb on it, the sentence a
// deleted card leaves behind — is drawn in that printer's own message, which is
// pinned at the top of the chat and edited for ever. Every other screen, and every
// command typed with a slash, is drawn in the chat's console. The screen decides that,
// not the message the press arrived on: a card names its printer, and this only tells
// the board which message it is about to touch so that two painters do not queue
// behind each other for no reason.
//
// A press on an old message — one from a release before the chat held a console —
// therefore edits the console rather than the message whose button was pressed. That
// is the one visible cost of one message per purpose, and it is the same cost the
// chat already paid for a press on a screen that had been replaced.
func (c *Chat) Paint(build Builder) error {
	if c.Board == nil {
		return fmt.Errorf("bot: this handler has no board to paint")
	}

	if c.Fresh {
		return c.Board.RepostConsole(c.ChatID, build)
	}

	return c.Board.Paint(c.ChatID, c.device(), build)
}

// device answers which printer's message this press came from, and empty for the
// console or for a command typed into the chat.
//
// It is read from the store by the message id the press carries, which is the only
// thing about a press that says which of a chat's messages it was on: the callback
// payload names a printer, and a message already knows which printer it is about.
// Repost answers with a screen as a new message, replacing the one this chat held for
// it. It is what a request for a card does, so that a chat whose messages were cleared
// can be restored by asking rather than by restarting anything.
func (c *Chat) Repost(build Builder) error {
	if c.Board == nil {
		return fmt.Errorf("bot: this handler has no board to repost")
	}

	return c.Board.Repost(c.ChatID, c.device(), build)
}

func (c *Chat) device() string {
	if c.Board == nil || c.MessageID == 0 {
		return ""
	}

	held, known := c.Board.ViewForMessage(c.ChatID, c.MessageID)
	if !known {
		return ""
	}

	return held.Device
}

// permission is whether this module may operate one printer, as a screen needs
// it. It is asked on the send queue's goroutine, inside a builder, because it is
// one host call the first time and a kept answer for the next minute.
func (c *Chat) permission(ctx context.Context, deviceID string) Controls {
	if c.Control == nil {
		return Controls{}
	}

	return c.Control.Of(ctx, deviceID)
}

// subject is this module's own principal, and empty on a handler built with no
// control: a screen then says `sink:<this module's instance name>` rather than
// naming somebody else's.
func (c *Chat) subject() string { return c.Control.Subject() }

// Doc is the document as this process holds it, or an empty one on an instance
// with no store. A handler that writes goes through Update instead.
func (c *Chat) Doc() store.Document {
	if c.Store == nil {
		return store.Document{}
	}

	return c.Store.Doc()
}

// Update applies one change to the store, and answers the refusal a module with
// no directory earns.
func (c *Chat) Update(change func(*store.Document) error) error {
	if c.Store == nil {
		return store.ErrNoDirectory
	}

	return c.Store.Update(change)
}

// ---- short ids -----------------------------------------------------------

// codeAlphabet is base32 without padding, lower case: an id a button carries
// that a person never has to read.
//
//nolint:gochecknoglobals // a closed alphabet, read and never written.
var codeAlphabet = base32.NewEncoding("abcdefghijkmnpqrstuvwxyz23456789").WithPadding(base32.NoPadding)

// CodeLength is how much of a printer id's digest a button carries. Eight
// characters of base32 is forty bits: the same code names the same printer for
// ever, and two printers in one farm colliding is not a thing that happens at
// this scale.
const CodeLength = 8

// Code is the short stable id a printer's buttons carry.
//
// callback_data is capped at 64 bytes and a printer's name is not, so a button
// displays the name and carries this: a function of the device id, stable across
// restarts, and never the name or a path. The fleet resolves it back to the
// device it names, so no table has to be kept.
func Code(deviceID string) string {
	sum := sha256.Sum256([]byte(deviceID))

	return codeAlphabet.EncodeToString(sum[:])[:CodeLength]
}

// Resolve answers which printer a code names, among the printers this module can
// see. A code for a printer that has left the farm resolves to nothing, which is
// the honest answer to a button from Tuesday.
func Resolve(code string, snapshots []printer.Snapshot) (printer.Snapshot, bool) {
	code = strings.TrimSpace(code)
	if code == "" {
		return printer.Snapshot{}, false
	}

	for _, snapshot := range snapshots {
		if Code(snapshot.ID) == code {
			return snapshot, true
		}
	}

	return printer.Snapshot{}, false
}

// find answers one printer this module can see, by its device id.
func find(deviceID string, snapshots []printer.Snapshot) (printer.Snapshot, bool) {
	for _, snapshot := range snapshots {
		if snapshot.ID == deviceID {
			return snapshot, true
		}
	}

	return printer.Snapshot{}, false
}

// ---- words a message uses -------------------------------------------------

// nameOf is what a screen calls a printer: the operator's name for it, and its
// id for one nobody has named.
func nameOf(snapshot printer.Snapshot) string {
	if name := strings.TrimSpace(snapshot.Name); name != "" {
		return name
	}

	return snapshot.ID
}

// wordOf is the printer's state word in lower case, and "unknown" when it has
// reported none this build can read.
func wordOf(snapshot printer.Snapshot) string {
	word := snapshot.Word()
	if !word.Known || strings.TrimSpace(word.Value) == "" {
		return "unknown"
	}

	return strings.ToLower(word.Value)
}

// percent is a progress reading as whole percent, refusing a figure outside the
// range a progress can have.
func percent(value float64) string {
	switch {
	case value < 0:
		return "0"
	case value > 100:
		return "100"
	}

	return fmt.Sprintf("%.0f", value)
}

// duration is a length of time as a chat reads it: 12m, 1h 12m, 2d 3h.
func duration(d time.Duration) string {
	if d <= 0 {
		return "<1m"
	}

	minutes := int(d.Round(time.Minute) / time.Minute)
	if minutes < 1 {
		return "<1m"
	}

	hours := minutes / 60
	minutes -= hours * 60

	switch {
	case hours == 0:
		return fmt.Sprintf("%dm", minutes)
	case hours < 24:
		if minutes == 0 {
			return fmt.Sprintf("%dh", hours)
		}

		return fmt.Sprintf("%dh %dm", hours, minutes)
	}

	days := hours / 24
	hours -= days * 24

	if hours == 0 {
		return fmt.Sprintf("%dd", days)
	}

	return fmt.Sprintf("%dd %dh", days, hours)
}

// age is how long ago something was, as a chat reads it. Nothing is "0m ago": a
// reading younger than a minute is "just now".
func age(d time.Duration) string {
	if d < time.Minute {
		return "just now"
	}

	return duration(d) + " ago"
}

// plural renders a count and its noun.
func plural(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}

	return fmt.Sprintf("%d %ss", count, noun)
}

// quote is a name in the middle of a sentence.
func quote(name string) string { return "\"" + strings.TrimSpace(name) + "\"" }
