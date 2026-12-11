package bot

import (
	"errors"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// Authorizer is who may talk to this bot and what they may do, read from the
// module's own store on every question.
//
// Nothing is cached. An admin who removes somebody expects the next message from
// that person to be refused, and a cached allowlist would answer the old one
// until the next restart — which is exactly the delay a settings save used to
// cost and this design exists to avoid.
type Authorizer struct {
	store *store.Store
	now   func() time.Time
	logf  func(format string, args ...any)
}

// NewAuthorizer builds the authorizer over a store, which may be nil for a module
// the operator granted no directory.
func NewAuthorizer(st *store.Store, logf func(format string, args ...any)) *Authorizer {
	if logf == nil {
		logf = func(string, ...any) {}
	}

	return &Authorizer{store: st, now: time.Now, logf: logf}
}

// Person answers who one numeric user id is, and false when the allowlist does
// not hold them.
func (a *Authorizer) Person(id int64) (store.Person, bool) {
	if a.store == nil || id == 0 {
		return store.Person{}, false
	}

	return a.store.Doc().PersonByID(id)
}

// Allowed reports whether a user id may talk to the bot.
func (a *Authorizer) Allowed(id int64) bool {
	_, ok := a.Person(id)

	return ok
}

// Admin reports whether a user id is an admin, on the document as it stands now.
//
// Every admin action calls this at the moment it acts, never on the state that
// drew the button: a person removed between the drawing and the press is not an
// admin because the keyboard said so.
func (a *Authorizer) Admin(id int64) bool {
	person, ok := a.Person(id)

	return ok && person.IsAdmin()
}

// Admins is every admin, in the order they were admitted.
func (a *Authorizer) Admins() []store.Person {
	if a.store == nil {
		return nil
	}

	return a.store.Doc().Admins()
}

// People is the allowlist.
func (a *Authorizer) People() []store.Person {
	if a.store == nil {
		return nil
	}

	return a.store.Doc().PeopleList()
}

// FarmChats is every chat the bot speaks in.
func (a *Authorizer) FarmChats() []int64 {
	if a.store == nil {
		return nil
	}

	return a.store.Doc().FarmChats()
}

// IsFarmChat reports whether the bot speaks in one chat.
func (a *Authorizer) IsFarmChat(chatID int64) bool {
	if a.store == nil {
		return false
	}

	return a.store.Doc().ChatAllowed(chatID)
}

// BindChat records a chat the bot speaks in, once. It is what an admin's /start
// in a group does, and it is idempotent: the same group saying hello twice is one
// chat.
func (a *Authorizer) BindChat(chatID int64, title, kind string) (bool, error) {
	if a.store == nil {
		return false, store.ErrNoDirectory
	}

	added := false

	err := a.store.Update(func(doc *store.Document) error {
		if doc.ChatAllowed(chatID) {
			// A chat bound by a release that did not record its kind learns one here, because
			// whether a chat is one person or a group decides whether news is a message or a line.
			doc.SetChatKind(chatID, kind)

			return nil
		}

		added = true

		return doc.AddChat(store.Chat{ID: chatID, Title: title, Kind: kind, AddedAt: a.now().UTC()})
	})
	if err != nil {
		return false, err
	}

	return added, nil
}

// seedPlaceholder is the name an older release wrote for the first admin, before
// there was anything better to call them. It is not a name: a screen that printed it
// said "the first admin" where a person belongs. A document that still carries it is
// repaired at start rather than shown, and the screen falls back to the numeric id
// until Telegram answers with the real profile — see internal/bot/profile.go.
const seedPlaceholder = "the first admin"

// Seed writes the first admin from the settings into the allowlist, once in the
// life of a document.
//
// admin_user_id is a migration source and not an editor: the settings pane names
// the person who can admit everybody else, and from the first start the store is
// where the list lives. A second start reads Seeded and does nothing, so an admin
// removed in Telegram does not come back when the module restarts.
//
// The person is written with their id and their role and no name at all. A name this
// module made up is worse than no name: the screen puts the id where the name would
// be, which is a fact, and the first update from that person — or one getChat at
// start — fills in what Telegram says they are called.
func (a *Authorizer) Seed(adminID int64) error {
	if a.store == nil {
		return nil
	}

	doc := a.store.Doc()
	placeholder := carriesSeedPlaceholder(doc)

	if adminID == 0 && !placeholder {
		return nil
	}

	if doc.Seeded && !placeholder {
		return nil
	}

	at := a.now().UTC()

	return a.store.Update(func(held *store.Document) error {
		for index := range held.People {
			if held.People[index].Name == seedPlaceholder {
				held.People[index].Name = ""
			}
		}

		if adminID == 0 {
			return nil
		}

		held.Seeded = true

		if person, known := held.PersonByID(adminID); known {
			if person.IsAdmin() {
				return nil
			}

			for index := range held.People {
				if held.People[index].ID == adminID {
					held.People[index].Role = store.RoleAdmin
				}
			}

			return nil
		}

		return held.AddPerson(store.Person{
			ID:      adminID,
			Role:    store.RoleAdmin,
			AddedAt: at,
		})
	})
}

// carriesSeedPlaceholder reports whether a document still holds the name an older
// release invented for the seeded admin.
func carriesSeedPlaceholder(doc store.Document) bool {
	for _, person := range doc.People {
		if person.Name == seedPlaceholder {
			return true
		}
	}

	return false
}

// AddMember writes one person onto the allowlist. It is the operator's route,
// beside the door an admin answers in the chat.
func (a *Authorizer) AddMember(id int64, name, role string, by int64) error {
	if a.store == nil {
		return store.ErrNoDirectory
	}

	if id == 0 {
		return errors.New("bot: that is not a user id")
	}

	at := a.now().UTC()

	return a.store.Update(func(doc *store.Document) error {
		return doc.AddPerson(store.Person{ID: id, Name: name, Role: role, AddedBy: by, AddedAt: at})
	})
}

// RemoveMember takes one person off the allowlist, refusing the last admin.
func (a *Authorizer) RemoveMember(id int64, by int64) error {
	if a.store == nil {
		return store.ErrNoDirectory
	}

	at := a.now().UTC()

	err := a.store.Update(func(doc *store.Document) error {
		return doc.RemovePerson(id, by, at)
	})
	if err != nil {
		return err
	}

	a.logf("person %d was removed from the allowlist by %d", id, by)

	return nil
}
