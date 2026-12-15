package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Door is how somebody gets in.
//
// A bot is reachable by anybody who learns its name, and a module acts as itself:
// the Connect server never sees the person behind a button press, so everything
// between "a stranger found the bot" and "pause my printer" is this allowlist. A
// chat that answered itself — "the first one to say hello wins" — would hand a
// farm to whoever found it first.
//
// So a stranger's message is a request: it is recorded, every admin is told who
// asked and given [Let in] and [Deny], and nothing happens until an admin
// answers. A request nobody answers expires after a day, at most twenty wait at
// once, and a refusal is kept so the same person asking again is not announced to
// everybody a second time.
//
// # The one thing a bot cannot do
//
// A bot may not open a conversation: Telegram refuses a message to somebody who
// has never messaged the bot, with a 403. So an admin who has never sent the bot
// anything cannot be reached privately, and the approval prompt has nobody to go
// to. That case is said out loud — one line in the chat where the stranger asked,
// saying what an administrator has to do, and naming none of them — and the rest
// goes to the log, which is where the operator reads which admin it was. It is
// also why the README tells the operator to DM the bot once before expecting an
// approval prompt.
type Door struct {
	store     *store.Store
	queue     Queue
	client    Sender
	admins    func() []store.Person
	farmChats func() []int64
	farmName  string
	now       func() time.Time
	logf      func(format string, args ...any)

	mu          sync.Mutex
	unreachable map[int64]bool
}

// NewDoor builds the door.
func NewDoor(st *store.Store, queue Queue, client Sender, admins func() []store.Person,
	farmChats func() []int64, farmName string, logf func(format string, args ...any),
) *Door {
	if logf == nil {
		logf = func(string, ...any) {}
	}

	if admins == nil {
		admins = func() []store.Person { return nil }
	}

	if farmChats == nil {
		farmChats = func() []int64 { return nil }
	}

	return &Door{
		store:       st,
		queue:       queue,
		client:      client,
		admins:      admins,
		farmChats:   farmChats,
		farmName:    farmName,
		now:         time.Now,
		logf:        logf,
		unreachable: map[int64]bool{},
	}
}

// Ask records one request to join and tells every admin, and answers what the
// person asking should be told.
//
// It is safe to call on a message and on a button press alike: whether somebody
// messaged the bot or hit /start, a stranger is a stranger.
func (d *Door) Ask(person telegram.User, chat telegram.Chat) string {
	if d.store == nil {
		return "I cannot remember a request on this install: whoever runs " + d.farmName +
			" has granted the module no directory to keep one in."
	}

	if person.ID == 0 {
		return "Telegram told me nothing about who you are, so I cannot ask anybody to let you in."
	}

	request := store.Request{
		ID:       person.ID,
		Name:     displayName(person),
		Username: strings.TrimSpace(person.Username),
		ChatID:   chat.ID,
	}

	fresh := false

	err := d.store.Update(func(doc *store.Document) error {
		var inner error

		fresh, inner = doc.AddRequest(request, d.now().UTC())

		return inner
	})
	switch {
	case errors.Is(err, store.ErrTooManyRequests):
		return "Too many people are already waiting to be let in. Whoever runs " + d.farmName +
			" has to answer those first."
	case err != nil:
		d.logf("a join request could not be saved: %v", err)

		return "I could not record that request. Whoever runs " + d.farmName +
			" should look at the module's log."
	}

	if !fresh {
		return "Your request is already with somebody who can let you in."
	}

	d.logf("person %d (%s) asked to join from chat %d", person.ID, displayName(person), chat.ID)

	request.RequestedAt = d.now().UTC()
	d.tellAdmins(request)

	return "I have asked somebody who can let you in. They will answer in " + d.farmName + "."
}

// tellAdmins DMs every admin with the request and its two buttons.
func (d *Door) tellAdmins(request store.Request) {
	admins := d.admins()
	if len(admins) == 0 {
		d.logf("nobody can admit anybody: the allowlist holds no admin. Set admin_user_id on the settings page")

		return
	}

	text := "Someone wants into " + d.farmName + ":\n" + describeRequest(request)

	for _, admin := range admins {
		admin := admin

		err := d.queue.Enqueue(admin.ID, func(ctx context.Context) (telegram.Message, error) {
			sent, err := d.client.SendMessage(ctx, telegram.SendMessageParams{
				ChatID:      admin.ID,
				Text:        text,
				ReplyMarkup: requestButtons(request.ID),
			})
			if err != nil {
				d.unreachableAdmin(admin, request, err)

				return sent, err
			}

			return sent, nil
		})
		if err != nil {
			d.logf("the approval prompt for %d could not be queued to admin %d: %v", request.ID, admin.ID, err)
		}
	}
}

// unreachableAdmin says, once, that an admin cannot be reached privately.
//
// A bot cannot open a conversation with somebody who has never messaged it, so
// this is a real state and not a fault of the module's: the admin has to send the
// bot anything at all in a private chat, once. Saying it in the chat where the
// stranger asked is the only place it can be said, and saying it once per admin
// per process is what keeps it from becoming the bot's whole vocabulary.
func (d *Door) unreachableAdmin(admin store.Person, request store.Request, cause error) {
	d.logf("the approval prompt for person %d could not be sent to admin %d: %v", request.ID, admin.ID, cause)

	d.mu.Lock()
	said := d.unreachable[admin.ID]
	d.unreachable[admin.ID] = true
	d.mu.Unlock()

	if said {
		return
	}

	where := request.ChatID
	if where == 0 {
		if chats := d.farmChats(); len(chats) > 0 {
			where = chats[0]
		}
	}

	if where == 0 {
		return
	}

	// This line lands in the requester's chat, and a requester is by definition not
	// admitted: nothing about the people who run the farm is theirs to read. So it
	// names no administrator — not a name, not a handle, not an id. Which admin could
	// not be reached is in the log, where the operator reads it.
	line := fmt.Sprintf("%s wants in (%d), but I cannot reach an administrator privately yet: an administrator has to send me any message in a private chat once, and then I can ask them.",
		displayName(telegram.User{ID: request.ID, FirstName: request.Name, Username: request.Username}),
		request.ID)

	err := d.queue.Enqueue(where, func(ctx context.Context) (telegram.Message, error) {
		return d.client.SendMessage(ctx, telegram.SendMessageParams{ChatID: where, Text: line})
	})
	if err != nil {
		d.logf("the note about admin %d being unreachable was not queued: %v", admin.ID, err)
	}
}

// Welcome is the short message a person gets when an admin lets them in.
func (d *Door) Welcome(person store.Person) string {
	name := strings.TrimSpace(person.Name)
	if name == "" {
		name = "you"
	}

	return "You are in: " + d.farmName + " answers you now, " + name +
		".\n/start shows the menu; every button there is yours to press."
}

// describeRequest is how an admin reads a stranger: a name, a handle and the
// number that is the only thing here which cannot be changed to something else.
func describeRequest(request store.Request) string {
	line := strings.TrimSpace(request.Name)
	if line == "" {
		line = "somebody with no name in their profile"
	}

	if handle := strings.TrimSpace(request.Username); handle != "" {
		line += " (@" + handle + ")"
	}

	return line + "\nid " + fmt.Sprintf("%d", request.ID)
}

// requestButtons is [Let in] and [Deny], carrying the person's numeric id.
func requestButtons(id int64) *telegram.InlineKeyboardMarkup {
	return &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{{
		{Text: "Let in", CallbackData: fmt.Sprintf("%s:%d", cbLetIn, id)},
		{Text: "Deny", CallbackData: fmt.Sprintf("%s:%d", cbDeny, id)},
	}}}
}

// displayName is the closest thing Telegram gave to a person's name: the whole name
// when it gave one, their handle when it gave only that, and their id when it gave
// neither — never a word this package made up.
func displayName(person telegram.User) string {
	for _, held := range []string{fullName(person.FirstName, person.LastName), person.Username} {
		if trimmed := strings.TrimSpace(held); trimmed != "" {
			return trimmed
		}
	}

	return fmt.Sprintf("%d", person.ID)
}
