package bot

import (
	"context"
	"strings"
	"sync"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Chats is the one read the profile learner makes of Telegram: what the server says
// about one chat, by its numeric id. *telegram.Client satisfies it.
type Chats interface {
	GetChat(ctx context.Context, chatID int64) (telegram.Chat, error)
}

// Profile keeps what Telegram says about the people this bot answers.
//
// The numeric id is the identity and it never changes — but a screen that shows only
// an id shows a number. Two lanes fill in the rest, and both are best effort:
//
//   - An update from somebody already on the allowlist carries their first name,
//     last name and username, which is fresher than anything the store holds, so it
//     is recorded as it arrives. No host call, no ask.
//   - When the store holds no name at all, Telegram is asked directly with getChat:
//     once per person, at start and again when the people screen is opened, and only
//     for somebody whose profile is still unknown. A bot may only ask about somebody
//     who has talked to it, so a refusal is an ordinary answer rather than a fault:
//     it is logged once and never retried in a loop, and the screen keeps the id.
//
// Neither lane may fail a command. A store that cannot be written is a log line; the
// person is still allowed, and still named by whatever the store does hold.
type Profile struct {
	store *store.Store
	chats Chats
	logf  func(format string, args ...any)

	mu    sync.Mutex
	asked map[int64]bool
}

// NewProfile builds the learner over a store and the client that answers getChat. A
// nil store or a nil client builds nil, which every method answers safely: a module
// with no directory has nothing to learn into, and one with no token cannot ask.
func NewProfile(st *store.Store, chats Chats, logf func(format string, args ...any)) *Profile {
	if st == nil || chats == nil {
		return nil
	}

	if logf == nil {
		logf = func(string, ...any) {}
	}

	return &Profile{store: st, chats: chats, logf: logf, asked: map[int64]bool{}}
}

// Learn records what one update said about somebody the store already knows. It is
// silent about anybody else: being named is not being admitted, and a stranger's
// words belong to the door.
func (p *Profile) Learn(user telegram.User) {
	if p == nil || user.ID == 0 {
		return
	}

	person, known := p.store.Doc().PersonByID(user.ID)
	if !known {
		return
	}

	name := fullName(user.FirstName, user.LastName)
	handle := strings.TrimSpace(user.Username)

	// An update that carried no name is not a person who lost their name. Telegram
	// always sends first_name for a human, and a partial update must not erase what
	// the store already holds.
	if name == "" {
		name = person.Name
	}

	if handle == "" {
		handle = person.Username
	}

	if name == person.Name && handle == person.Username {
		return
	}

	if err := p.record(user.ID, name, handle); err != nil {
		p.logf("person %d's profile could not be saved: %v", user.ID, err)
	}
}

// Fill asks Telegram about every person whose name the store does not hold, and asks
// about each of them once for the life of this process.
func (p *Profile) Fill(ctx context.Context, people []store.Person) {
	if p == nil {
		return
	}

	for _, person := range people {
		if strings.TrimSpace(person.Name) != "" {
			continue
		}

		p.ask(ctx, person.ID)
	}
}

// ask is the one getChat for one person, however many times a screen is opened.
func (p *Profile) ask(ctx context.Context, id int64) {
	p.mu.Lock()
	asked := p.asked[id]
	p.asked[id] = true
	p.mu.Unlock()

	if asked {
		return
	}

	chat, err := p.chats.GetChat(ctx, id)
	if err != nil {
		// The expected answer for somebody who has never messaged the bot. One line,
		// and no retry: a loop of refusals is a log nobody can read.
		p.logf("Telegram would not say who person %d is (%v); they show by their id until they message the bot", id, err)

		return
	}

	name := fullName(chat.FirstName, chat.LastName)
	handle := strings.TrimSpace(chat.Username)

	if name == "" && handle == "" {
		p.logf("Telegram answered for person %d with no name and no handle; they show by their id", id)

		return
	}

	if err := p.record(id, name, handle); err != nil {
		p.logf("person %d's profile could not be saved: %v", id, err)

		return
	}

	p.logf("learned person %d from Telegram: %s", id, strings.TrimSpace(name+" "+handle))
}

// record writes one person's name and handle. Its failure is a log line at every
// caller, by contract.
func (p *Profile) record(id int64, name, handle string) error {
	return p.store.Update(func(doc *store.Document) error {
		return doc.SetProfile(id, name, handle)
	})
}

// fullName is the name Telegram gives a person, in one line.
func fullName(first, last string) string {
	return strings.TrimSpace(strings.TrimSpace(first) + " " + strings.TrimSpace(last))
}
