package bot

import (
	"context"
	"fmt"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Register adds the commands this bot answers.
//
// It is the whole menu: /start, /fleet, /jobs, /alerts, /people and /help. There
// is deliberately no /pause, /resume or /stop — a command that needs a printer
// argument is a command somebody will typo, and Telegram's command box
// autocompletes a bare /stop, which is a destructive action behind an
// autocomplete. Those live behind buttons that exist only when the printer
// accepts the verb.
func Register(registry *Registry) error {
	commands := []Command{
		{
			Name:    "start",
			Usage:   "/start — the menu, and the way in",
			Summary: "The menu: fleet, jobs, alerts, people, help",
			Menu:    true,
			Run:     start,
		},
		{
			Name:    "fleet",
			Usage:   "/fleet — every printer, one line each",
			Summary: "Every printer: its state, progress and time left",
			Menu:    true,
			Run:     fleet,
		},
		{
			Name:    "jobs",
			Usage:   "/jobs — the last prints that ended",
			Summary: "The last ten prints that ended",
			Menu:    true,
			Run:     jobs,
		},
		{
			Name:    "alerts",
			Usage:   "/alerts — what needs you now, and how loud this chat is",
			Summary: "What needs attention now, and this chat's alerts",
			Menu:    true,
			Run:     alerts,
		},
		{
			Name:    "people",
			Usage:   "/people — who may use this bot (admins only)",
			Summary: "Who is waiting and who is in — admins only",
			Menu:    true,
			Run:     people,
		},
		{
			Name:    "help",
			Usage:   "/help — what this bot is, and why a button is missing",
			Summary: "What this bot answers and who may press what",
			Menu:    true,
			Run:     help,
		},
	}

	for _, command := range commands {
		if err := registry.Add(command); err != nil {
			return err
		}
	}

	return nil
}

// start is both the door and the menu.
//
// An allowed person gets the menu as a keyboard. A stranger never reaches here:
// the runner answers a message from somebody the allowlist does not hold with the
// join-request path, which is the other outcome of the same message. One handler
// and one command, two doors — because "start" is the only thing a person who has
// just found a bot knows how to type.
func start(_ context.Context, chat *Chat) error {
	return chat.Paint(Static(MenuPage(chat.FarmName)))
}

// fleet draws every printer this module may see.
func fleet(_ context.Context, chat *Chat) error {
	if chat.Farm == nil {
		return chat.Say("No printer has been read yet. This Connect instance may know none.")
	}

	return chat.Paint(Static(FleetPage(chat.FarmName, chat.Farm.Snapshots(), chat.Now, recallOf(chat.Doc()))))
}

// fleetAnswer is the farm as a message of its own rather than as the console's screen.
//
// It is FleetPage's own text, so the answer and the console cannot describe the same
// printer differently; the difference between them is the delivery. A screen is an edit
// of a message the chat already holds, which is right for a group where every word would
// otherwise add a screen — and wrong for a private chat, where the person typed into a
// bot they were not sure was alive and has no way to know that the message above them
// just changed. Telegram tells nobody when a message is edited, so the answer to "are you
// there" has to be a message.
func fleetAnswer(chat *Chat) string {
	if chat.Farm == nil {
		return "No printer has been read yet. This Connect instance may know none."
	}

	return FleetPage(chat.FarmName, chat.Farm.Snapshots(), chat.Now, recallOf(chat.Doc())).Text
}

// jobs draws the last prints that ended, newest first.
//
// The read is one host call and it happens on the send queue's goroutine, inside
// the builder: /jobs is a screen somebody asked for, not a notification, and a
// handler that waited on the host would hold up the next update.
func jobs(_ context.Context, chat *Chat) error {
	return chat.Paint(func(ctx context.Context) (Page, error) {
		held, err := chat.Farm.History(ctx, historyLimit)
		if err != nil {
			chat.Logf("the job history could not be read: %v", err)

			return Page{
				Screen: store.ScreenJobs,
				Text:   "The prints that ended could not be read from the server. Try again in a moment.",
				Keys:   keyboard([]telegram.InlineKeyboardButton{back("fl", "‹ Farm")}),
			}, nil
		}

		return JobsPage(held, chat.Now), nil
	})
}

// historyLimit is how many ended prints /jobs draws. Ten is what one thumb reads
// and what the operator asked for.
const historyLimit = 10

// alerts draws what needs a person right now across the farm, and how loud this chat
// is with the three buttons that change it.
func alerts(_ context.Context, chat *Chat) error {
	return chat.Paint(Static(alertsPageOf(chat)))
}

// alertsPageOf renders the alerts screen from the farm as it stands and from this
// chat's own volume and mutes.
func alertsPageOf(chat *Chat) Page {
	doc := chat.Doc()

	var snapshots []printer.Snapshot
	if chat.Farm != nil {
		snapshots = chat.Farm.Snapshots()
	}

	return AlertsPage(chat.FarmName, snapshots, doc.Volume(chat.ChatID),
		func(deviceID string) bool { return doc.Muted(chat.ChatID, deviceID) })
}

// people is an admin's screen: who is waiting, who is in, and the buttons that
// change both. A member gets a plain refusal, and the refusal is logged, because
// "somebody tried an admin button" is a thing an operator may want to know.
//
// It is a builder rather than a static page because somebody whose profile the store
// never learned is a number on the screen: the ask is one getChat per person per
// process, and it happens here, on the send queue's goroutine, rather than on the
// poll's. A refusal is expected and is a log line, never a failed screen.
func people(_ context.Context, chat *Chat) error {
	if !chat.Doc().IsAdmin(chat.User.ID) {
		chat.Logf("user %d pressed %s: not an admin, so refused", chat.User.ID, "/people")

		return chat.Say("Only an admin may see or change who uses this bot.")
	}

	return chat.Paint(func(ctx context.Context) (Page, error) {
		if chat.Profiles != nil {
			chat.Profiles.Fill(ctx, chat.Doc().PeopleList())
		}

		return peoplePageOf(chat.Doc(), chat.Now), nil
	})
}

// peoplePageOf renders the admin screen from one document.
func peoplePageOf(doc store.Document, at time.Time) Page {
	return PeoplePage(doc.PendingRequests(at), doc.PeopleList())
}

// help says what this bot is, who may press what, and why a button is missing.
func help(_ context.Context, chat *Chat) error {
	return chat.Paint(Static(HelpPage(chat.FarmName, chat.Guard, chat.Store != nil, chat.subject())))
}

// card paints one printer's card, and is what a name button and a notification's
// [Card] button both open.
// card answers a request for one printer's card, and posts it rather than editing the
// card it last posted. Pressing a printer is how a person gets its card back after
// clearing their chat, and an edit into a message they cannot see would look like a
// module that had stopped working.
func card(chat *Chat, code string) error {
	// A printer that has left the farm has no card anybody can ask for again, so the
	// message the press came from is answered in place. A card that can still be drawn
	// is posted fresh, and the one it replaces removed: that is what makes a chat whose
	// messages were cleared recoverable by asking for the printer again.
	if _, known := Resolve(code, chat.Farm.Snapshots()); !known {
		return chat.Paint(func(ctx context.Context) (Page, error) {
			return gonePage(chat.FarmName, chat.device()), nil
		})
	}

	return chat.Repost(func(ctx context.Context) (Page, error) {
		snapshot, known := Resolve(code, chat.Farm.Snapshots())
		if !known {
			// The printer has left the farm, and the message this press came from is
			// still its own: the card becomes a card of a machine that is gone,
			// in the place the person is looking, rather than a sentence in the
			// console underneath it. A press from the console has no printer to name
			// and answers there.
			return gonePage(chat.FarmName, chat.device()), nil
		}

		device, err := chat.Farm.Record(ctx, snapshot.ID)
		if err != nil {
			chat.Logf("printer %s could not be read: %v", snapshot.ID, err)

			return Page{
				Screen: store.ScreenCard,
				Text:   nameOf(snapshot) + " — the server could not answer for this printer. Try again in a moment.",
				Keys: keyboard(
					[]telegram.InlineKeyboardButton{btn("⟳ Refresh", "c:"+code)},
					[]telegram.InlineKeyboardButton{back("fl", "‹ Farm")},
				),
				Device: snapshot.ID,
			}, nil
		}

		return CardPage(snapshot, device, chat.Guard, chat.permission(ctx, snapshot.ID),
			chat.Now, recallOf(chat.Doc()), chat.facts(snapshot)), nil
	})
}

// refresh redraws the screen the message a press came on is already showing.
//
// It is the one button that is a function of what the message holds rather than of
// what was pressed, so a card refreshes as a card and people refreshes as people. The
// message is found by its id in this chat rather than assumed to be the console: a
// Refresh under a printer's card redraws that card, and a Refresh under the console
// redraws whatever command screen the console is on.
func refresh(chat *Chat) error {
	held, known := chat.Board.ViewForMessage(chat.ChatID, chat.MessageID)
	if !known {
		return fleet(context.Background(), chat)
	}

	// A message about a printer is its card, whatever screen it happens to be on: a
	// confirmation has no nonce that can still stop anything, so the card is the
	// honest screen to come back to.
	if held.Device != "" {
		return card(chat, Code(held.Device))
	}

	switch held.Screen {
	case store.ScreenPeople:
		return people(context.Background(), chat)

	case store.ScreenAlerts:
		return alerts(context.Background(), chat)

	case store.ScreenJobs:
		return jobs(context.Background(), chat)

	case store.ScreenPerson:
		return personPage(chat, held.Person)
	}

	return fleet(context.Background(), chat)
}

// personPage shows one admitted person.
func personPage(chat *Chat, id int64) error {
	doc := chat.Doc()

	person, known := doc.PersonByID(id)
	if !known {
		return chat.Say("That person is not on the list any more.")
	}

	lastAdmin := person.IsAdmin() && len(doc.Admins()) == 1

	return chat.Paint(Static(PersonPage(person, addedBy(doc, person), lastAdmin)))
}

// addedBy is what a screen calls whoever let one person in, and empty when that
// person is no longer on the list or the removal was made through a route, whose
// caller is the host's principal and not a person this module can name.
func addedBy(doc store.Document, person store.Person) string {
	if person.AddedBy == 0 {
		return ""
	}

	if adder, known := doc.PersonByID(person.AddedBy); known {
		return personIdentity(adder.Name, adder.Username, adder.ID)
	}

	return fmt.Sprintf("%d", person.AddedBy)
}

// mute silences one printer in this chat, and says so.
func mute(chat *Chat, code string) error {
	snapshot, known := Resolve(code, chat.Farm.Snapshots())
	if !known {
		return chat.Say("That printer is not one I can see any more, so there is nothing to mute.")
	}

	err := chat.Update(func(doc *store.Document) error {
		doc.Mute(chat.ChatID, snapshot.ID, chat.Now.UTC())

		return nil
	})
	if err != nil {
		chat.Logf("chat %d could not mute printer %s: %v", chat.ChatID, snapshot.ID, err)

		return chat.Say("That printer could not be muted. Try again in a moment.")
	}

	chat.Logf("chat %d muted printer %s", chat.ChatID, snapshot.ID)

	return chat.Say(nameOf(snapshot) + " is muted in this chat. The board still shows it; only the " +
		"notifications stop.")
}

// setVolume records one chat's alert volume.
func setVolume(chat *Chat, volume string) error {
	if !store.ValidVolume(volume) {
		return chat.Say("That is not a volume this bot has.")
	}

	err := chat.Update(func(doc *store.Document) error {
		return doc.SetVolume(chat.ChatID, volume)
	})
	if err != nil {
		chat.Logf("chat %d could not save a change: %v", chat.ChatID, err)

		return chat.Say("That could not be saved. Try again in a moment.")
	}

	chat.Logf("chat %d is on alerts: %s", chat.ChatID, volume)

	return alerts(context.Background(), chat)
}

// toggleMute mutes one printer in this chat or takes the mute back, from the alerts
// screen, and answers with the screen as it now stands.
//
// It writes the mute the store already keeps for this chat — the same row the
// notification's [Mute this printer] button writes — and it is a toggle because the
// screen shows both halves: a printer waiting on a person with its mute on offers the
// way to hear about it again.
func toggleMute(chat *Chat, code string) error {
	if chat.Farm == nil {
		return chat.Say("No printer has been read yet, so there is nothing to mute.")
	}

	snapshot, known := Resolve(code, chat.Farm.Snapshots())
	if !known {
		return chat.Say("That printer is not one I can see any more, so there is nothing to mute.")
	}

	muted := chat.Doc().Muted(chat.ChatID, snapshot.ID)

	err := chat.Update(func(doc *store.Document) error {
		if muted {
			doc.Unmute(chat.ChatID, snapshot.ID)

			return nil
		}

		doc.Mute(chat.ChatID, snapshot.ID, chat.Now.UTC())

		return nil
	})
	if err != nil {
		chat.Logf("chat %d could not save a change: %v", chat.ChatID, err)

		return chat.Say("That could not be saved. Try again in a moment.")
	}

	if muted {
		chat.Logf("chat %d is hearing about printer %s again", chat.ChatID, snapshot.ID)
	} else {
		chat.Logf("chat %d muted printer %s from the alerts screen", chat.ChatID, snapshot.ID)
	}

	return alerts(context.Background(), chat)
}

// letIn approves one waiting request.
func letIn(chat *Chat, id int64) error {
	if !chat.Doc().IsAdmin(chat.User.ID) {
		chat.Logf("user %d pressed let-in for %d: not an admin, so refused", chat.User.ID, id)

		return chat.Say("Only an admin may let somebody in.")
	}

	var admitted store.Person

	err := chat.Update(func(doc *store.Document) error {
		var inner error

		admitted, inner = doc.ApproveRequest(id, chat.User.ID, store.RoleMember, chat.Now.UTC())

		return inner
	})
	if err != nil {
		chat.Logf("the request from %d could not be approved: %v", id, err)

		return chat.Paint(Static(peoplePageOf(chat.Doc(), chat.Now)))
	}

	chat.Logf("user %d let person %d in", chat.User.ID, admitted.ID)

	// The new member hears it from the bot, in their own chat: a bot may only
	// message somebody who has already started a conversation with it, which is
	// why the welcome is queued and a failure is a log line rather than a
	// refusal of the approval the admin gave.
	if chat.Door != nil {
		welcome := chat.Door.Welcome(admitted)

		if err := chat.Queue.Enqueue(admitted.ID, func(ctx context.Context) (telegram.Message, error) {
			return chat.Client.SendMessage(ctx, telegram.SendMessageParams{ChatID: admitted.ID, Text: welcome})
		}); err != nil {
			chat.Logf("the welcome to %d was not queued: %v", admitted.ID, err)
		}
	}

	return chat.Paint(Static(peoplePageOf(chat.Doc(), chat.Now)))
}

// deny refuses one waiting request.
func deny(chat *Chat, id int64) error {
	if !chat.Doc().IsAdmin(chat.User.ID) {
		chat.Logf("user %d pressed deny for %d: not an admin, so refused", chat.User.ID, id)

		return chat.Say("Only an admin may turn somebody away.")
	}

	err := chat.Update(func(doc *store.Document) error {
		return doc.DenyRequest(id, chat.User.ID, chat.Now.UTC())
	})
	if err != nil {
		chat.Logf("the request from %d could not be refused: %v", id, err)
	} else {
		chat.Logf("user %d denied person %d", chat.User.ID, id)
	}

	return chat.Paint(Static(peoplePageOf(chat.Doc(), chat.Now)))
}

// removePerson takes somebody off the list.
func removePerson(chat *Chat, id int64) error {
	if !chat.Doc().IsAdmin(chat.User.ID) {
		chat.Logf("user %d pressed remove for %d: not an admin, so refused", chat.User.ID, id)

		return chat.Say("Only an admin may remove somebody.")
	}

	err := chat.Update(func(doc *store.Document) error {
		return doc.RemovePerson(id, chat.User.ID, chat.Now.UTC())
	})
	if err != nil {
		chat.Logf("person %d could not be removed: %v", id, err)

		return chat.Say("That person could not be removed. Try again in a moment.")
	}

	chat.Logf("user %d removed person %d", chat.User.ID, id)

	return chat.Paint(Static(peoplePageOf(chat.Doc(), chat.Now)))
}

// unknownCommand answers a slash this bot does not know.
func unknownCommand(chat *Chat, name string) error {
	return chat.Sayf("I do not know /%s.\n/help lists what I answer.", name)
}

// noStore is the sentence a handler gives when a screen would have to be
// remembered and the module has nowhere to remember it.
func noStore() string {
	return fmt.Sprintf("This install has no writable directory (%v), so nothing can be kept between screens.",
		store.ErrNoDirectory)
}
