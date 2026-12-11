package bot

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// poller is a long poll that answers a scripted batch and then waits for the test
// to end. It records the offsets it was asked for, which is how a restart's place is
// checked.
type poller struct {
	mu      sync.Mutex
	batches [][]telegram.Update
	offsets []int64
	menu    int
}

func (p *poller) GetUpdates(ctx context.Context, params telegram.GetUpdatesParams) ([]telegram.Update, error) {
	p.mu.Lock()
	p.offsets = append(p.offsets, params.Offset)

	if len(p.batches) == 0 {
		p.mu.Unlock()

		<-ctx.Done()

		return nil, ctx.Err()
	}

	batch := p.batches[0]
	p.batches = p.batches[1:]
	p.mu.Unlock()

	return batch, nil
}

func (p *poller) SetMyCommands(context.Context, []telegram.BotCommand) error {
	p.mu.Lock()
	p.menu++
	p.mu.Unlock()

	return nil
}

func (p *poller) asked() []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]int64(nil), p.offsets...)
}

// runner is one poll loop over the harness, with the real authorizer and board.
type fixture struct {
	runner *Runner
	poller *poller
	auth   *Authorizer
	store  *store.Store
	door   *Door
	held   *harness
}

// newFixture builds a runner over a store in a temporary directory.
func newFixture(t *testing.T, batches ...[]telegram.Update) *fixture {
	t.Helper()

	held := newHarness(t)

	auth := NewAuthorizer(held.store, t.Logf)

	registry := &Registry{}
	if err := Register(registry); err != nil {
		t.Fatalf("register: %v", err)
	}

	asked := &poller{batches: batches}

	door := NewDoor(held.store, held.chat.Queue, held.sender, auth.Admins, auth.FarmChats, "Garage farm", t.Logf)

	runner := NewRunner(RunnerOptions{Logf: t.Logf}, Wire{
		Telegram:    asked,
		Queue:       held.chat.Queue,
		Client:      held.sender,
		Registry:    registry,
		Authorizer:  auth,
		Board:       held.chat.Board,
		Farm:        held.farm,
		Guard:       held.chat.Guard,
		Door:        door,
		Outstanding: held.chat.Outstanding,
		FarmName:    "Garage farm",
		Offsets:     held.store,
	})

	return &fixture{runner: runner, poller: asked, auth: auth, store: held.store, door: door, held: held}
}

// run starts the poll loop and answers a function that stops it and waits.
func (f *fixture) run(t *testing.T) func() {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		f.runner.Run(ctx)
	}()

	return func() {
		cancel()
		<-done
	}
}

// waitFor waits until a condition holds, so a test about persistence does not sleep
// for longer than the write it is waiting for.
func waitFor(t *testing.T, what string, limit time.Duration, holds func() bool) {
	t.Helper()

	deadline := time.Now().Add(limit)

	for time.Now().Before(deadline) {
		if holds() {
			return
		}

		time.Sleep(2 * time.Millisecond)
	}

	t.Fatalf("waited %s for %s", limit, what)
}

// fleetUpdate is one "/fleet" typed by one person in one chat, and startUpdate is
// the same message with /start in it. A group's id is negative and a private chat's
// is the user's own, exactly as Telegram hands them over.
func fleetUpdate(id, userID int64, chatType string) telegram.Update {
	return commandUpdate(id, userID, chatType, "/fleet")
}

// startUpdate is one "/start".
func startUpdate(id, userID int64, chatType string) telegram.Update {
	return commandUpdate(id, userID, chatType, "/start")
}

// commandUpdate is one command typed in one chat.
func commandUpdate(id, userID int64, chatType, text string) telegram.Update {
	chatID := 100 + userID
	if chatType != "private" {
		chatID = -chatID
	}

	return telegram.Update{
		UpdateID: id,
		Message: &telegram.Message{
			MessageID: 11,
			From:      &telegram.User{ID: userID, FirstName: "Dana"},
			Chat:      telegram.Chat{ID: chatID, Type: chatType, Title: "the garage"},
			Text:      text,
		},
	}
}

// allow makes one person a member or an admin, which is what a fixture needs
// before it answers them at all.
func allow(t *testing.T, f *fixture, id int64, role string) {
	t.Helper()

	if err := f.store.Update(func(doc *store.Document) error {
		return doc.AddPerson(store.Person{ID: id, Name: "Dana", Role: role})
	}); err != nil {
		t.Fatalf("allow %d: %v", id, err)
	}
}

// isAudience reports whether a chat is one this bot speaks in.
func isAudience(f *fixture, chatID int64) bool {
	for _, id := range f.store.Doc().FarmChats() {
		if id == chatID {
			return true
		}
	}

	return false
}

// TestAPrivateChatBecomesAnAudience is the defect a live install found. Binding a
// chat refused anything that was not a group and only ran on /start, so a farmer
// who talked to the bot privately registered no chat — and every notification was
// addressed to nobody while the event was still marked announced.
func TestAPrivateChatBecomesAnAudience(t *testing.T) {
	f := newFixture(t, []telegram.Update{commandUpdate(1, 5, "private", "/fleet")})
	allow(t, f, 5, store.RoleAdmin)

	stop := f.run(t)
	defer stop()

	waitFor(t, "the private chat to become an audience", 3*time.Second, func() bool {
		return isAudience(f, 105)
	})
}

// TestAPressBindsTheChat: a farmer who only ever taps buttons has still told the
// bot where to reach him, so a press binds its chat too.
func TestAPressBindsTheChat(t *testing.T) {
	f := newFixture(t)
	allow(t, f, 5, store.RoleAdmin)

	press := telegram.Update{
		UpdateID: 1,
		CallbackQuery: &telegram.CallbackQuery{
			ID:   "cb-1",
			From: telegram.User{ID: 5, FirstName: "Dana"},
			Message: &telegram.Message{
				MessageID: 11,
				Chat:      telegram.Chat{ID: 105, Type: "private"},
			},
			Data: "fl",
		},
	}

	f.poller.batches = [][]telegram.Update{{press}}

	stop := f.run(t)
	defer stop()

	waitFor(t, "the pressed chat to become an audience", 3*time.Second, func() bool {
		return isAudience(f, 105)
	})
}

// TestOnlyAnAdminBindsAChat is the review finding: a chat is an audience for every
// notification, and any allowed person's command made theirs one — so a member's
// private chat could become the place the farm's notices arrived. The binding is the
// admin's act; a member's command still runs, it just does not decide where the bot
// speaks.
func TestOnlyAnAdminBindsAChat(t *testing.T) {
	f := newFixture(t,
		[]telegram.Update{commandUpdate(1, 5, "private", "/fleet")},
		[]telegram.Update{commandUpdate(2, 2, "private", "/fleet")},
	)
	allow(t, f, 5, store.RoleMember)
	allow(t, f, 2, store.RoleAdmin)

	stop := f.run(t)
	defer stop()

	waitFor(t, "the admin's chat to become an audience", 3*time.Second, func() bool {
		return isAudience(f, 102)
	})

	if isAudience(f, 105) {
		t.Fatalf("a member's chat became one this bot speaks in: %v", f.store.Doc().FarmChats())
	}

	// The member's command was answered all the same: it is the binding that is the
	// admin's, not the reading.
	if texts := f.held.sender.textsTo(105); len(texts) == 0 {
		t.Fatal("a member's /fleet was not answered at all")
	}
}

// TestAGroupIsStillAnAudience holds the behaviour that already worked.
func TestAGroupIsStillAnAudience(t *testing.T) {
	f := newFixture(t, []telegram.Update{startUpdate(1, 5, "group")})
	allow(t, f, 5, store.RoleAdmin)

	stop := f.run(t)
	defer stop()

	waitFor(t, "the group to become an audience", 3*time.Second, func() bool {
		return isAudience(f, -105)
	})
}

// TestAStrangerBindsNoChat is the other half of the rule: a chat is an audience,
// not an admission. A stranger's command reaches the door and registers nothing.
func TestAStrangerBindsNoChat(t *testing.T) {
	f := newFixture(t, []telegram.Update{commandUpdate(1, 9, "private", "/fleet")})

	stop := f.run(t)
	defer stop()

	waitFor(t, "the stranger to be recorded as waiting", 3*time.Second, func() bool {
		return len(f.store.Doc().PendingRequests(time.Now().UTC())) == 1
	})

	if isAudience(f, 109) {
		t.Fatalf("a stranger's chat was registered as one this bot speaks in")
	}

	if f.store.Doc().Allowed(9) {
		t.Fatalf("a stranger was admitted by binding a chat")
	}
}

// TestTheOffsetIsPersistedAcrossARestart is the long poll's place: the update is
// handled and only then confirmed, and the next process asks for the next one rather
// than replaying the batch.
func TestTheOffsetIsPersistedAcrossARestart(t *testing.T) {
	first := newFixture(t, []telegram.Update{fleetUpdate(5, 2, "private")})
	first.auth.Seed(2)

	stop := first.run(t)

	waitFor(t, "the update to be handled", 2*time.Second, func() bool {
		return first.store.NextOffset() == 6
	})

	stop()

	if got := first.store.LastHandled(); got != 5 {
		t.Fatalf("the last handled update reads %d, want 5", got)
	}

	// A second process over the same store, and the same update handed over again
	// as Telegram does after a restart.
	second := newFixture(t, []telegram.Update{fleetUpdate(5, 2, "private")})
	second.auth.Seed(2)

	restarted := NewRunner(RunnerOptions{Logf: t.Logf}, Wire{
		Telegram:   second.poller,
		Queue:      second.held.chat.Queue,
		Client:     second.held.sender,
		Registry:   &Registry{},
		Authorizer: second.auth,
		Board:      second.held.chat.Board,
		Farm:       second.held.farm,
		Guard:      second.held.chat.Guard,
		Door:       second.door,
		FarmName:   "Garage farm",
		Offsets:    first.store,
	})

	if got := restarted.offset(); got != 6 {
		t.Fatalf("the restart asks for offset %d, want 6", got)
	}

	if got := restarted.handled(); got != 5 {
		t.Fatalf("the restart has handled %d, want 5", got)
	}
}

// TestAStrangerIsSentToTheDoorAndNotToTheMenu is decision 4's other outcome: one
// command, two doors. A stranger's /start records a request and tells nobody in the
// conversation anything but the door's own sentence.
func TestAStrangerIsSentToTheDoorAndNotToTheMenu(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.runner.handle(context.Background(), startUpdate(1, 9, "private"))

	doc := f.store.Doc()

	if _, known := doc.RequestByID(9); !known {
		t.Fatal("the stranger's request was not recorded")
	}

	// The admins' approval prompt goes to the admin's own chat; what the stranger
	// reads is only what was sent into theirs.
	theirs := f.held.sender.textsTo(109)

	if len(theirs) != 1 {
		t.Fatalf("the stranger reads %v, want one answer", theirs)
	}

	if strings.Contains(theirs[0], "Everything this bot does is a button below") {
		t.Fatalf("a stranger was shown the menu: %q", theirs[0])
	}

	if !strings.Contains(theirs[0], "asked somebody who can let you in") {
		t.Fatalf("the stranger reads %q", theirs[0])
	}

	// And the admin was asked.
	asked := f.held.sender.textsTo(2)

	if len(asked) != 1 || !strings.Contains(asked[0], "wants into Garage farm") {
		t.Fatalf("the admin reads %v", asked)
	}
}

// TestAStrangerIsNotAnsweredInAGroup is the other half of the door: the bot does
// not talk in public to somebody it does not know, and the admins still hear about it.
func TestAStrangerIsNotAnsweredInAGroup(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.runner.handle(context.Background(), startUpdate(1, 9, "group"))

	if texts := f.held.sender.textsTo(-109); len(texts) != 0 {
		t.Fatalf("a stranger was answered in a group: %v", texts)
	}

	if _, known := f.store.Doc().RequestByID(9); !known {
		t.Fatal("the request was not recorded")
	}
}

// TestANonAdminPressingAnAdminButtonIsRefused is decision 5's rule: every admin
// action re-checks the store as it stands now, not the state that drew the button.
func TestANonAdminPressingAnAdminButtonIsRefused(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	member := store.Person{ID: 3, Name: "Robin", Role: store.RoleMember}
	if err := f.auth.AddMember(member.ID, member.Name, member.Role, 2); err != nil {
		t.Fatalf("add the member: %v", err)
	}

	f.runner.pressed(context.Background(), &telegram.CallbackQuery{
		ID:   "press-1",
		From: telegram.User{ID: 3, FirstName: "Robin"},
		Message: &telegram.Message{
			MessageID: 5,
			Chat:      telegram.Chat{ID: -100, Type: "group", Title: "the garage"},
		},
		Data: "pp",
	})

	answers := f.held.sender.answered()

	if len(answers) != 1 {
		t.Fatalf("%d answers to one press, want 1", len(answers))
	}

	if !strings.Contains(answers[0].Text, "Only an admin") || !answers[0].ShowAlert {
		t.Fatalf("the refusal reads %q (alert %v)", answers[0].Text, answers[0].ShowAlert)
	}

	for _, text := range f.held.sender.texts() {
		if strings.Contains(text, "Waiting:") {
			t.Fatalf("a member was shown the people screen: %q", text)
		}
	}
}

// TestAnAdminIsLetInAndTheStoreRecordsWhoDidIt is the door's other outcome: an
// approval writes the person onto the allowlist with the admin and the moment beside
// them, and the new member is welcomed.
func TestAnAdminIsLetInAndTheStoreRecordsWhoDidIt(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	if err := f.store.Update(func(doc *store.Document) error {
		_, err := doc.AddRequest(store.Request{ID: 9, Name: "Robin"}, time.Now())

		return err
	}); err != nil {
		t.Fatalf("record the request: %v", err)
	}

	f.runner.pressed(context.Background(), &telegram.CallbackQuery{
		ID:      "press-2",
		From:    telegram.User{ID: 2, FirstName: "Dana"},
		Message: &telegram.Message{MessageID: 5, Chat: telegram.Chat{ID: -100, Type: "group"}},
		Data:    "lt:9",
	})

	person, known := f.auth.Person(9)
	if !known {
		t.Fatal("the person was not let in")
	}

	if person.Role != store.RoleMember || person.AddedBy != 2 || person.AddedAt.IsZero() {
		t.Fatalf("the record reads %+v", person)
	}

	if _, waiting := f.store.Doc().RequestByID(9); waiting {
		t.Fatal("the request is still waiting after it was answered")
	}

	texts := f.held.sender.texts()

	welcomed := false

	for _, text := range texts {
		if strings.Contains(text, "You are in") {
			welcomed = true
		}
	}

	if !welcomed {
		t.Fatalf("the new member was not welcomed: %v", texts)
	}
}

// TestAnAllowedPersonGetsTheMenu is the first outcome of /start.
func TestAnAllowedPersonGetsTheMenu(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.runner.handle(context.Background(), startUpdate(1, 2, "private"))

	texts := f.held.sender.textsTo(102)

	if len(texts) == 0 || !strings.Contains(texts[0], "is here") {
		t.Fatalf("an allowed person reads %v", texts)
	}

	view, known := f.store.Doc().ViewFor(102, "")
	if !known || view.Screen != store.ScreenMenu {
		t.Fatalf("the chat's one message holds %+v", view)
	}
}

// TestACommandIsAnsweredInTheConsole is the rule this release turns around.
//
// The release before this one answered a command with a new message and deleted the
// previous screen, because editing a message a week up the history looked to the
// operator like a command that had done nothing. He then said what it cost him: he was
// clearing the chat to find the current state. So every command is an edit of one
// console message now, and the count of messages this test makes is the count the
// change is decided by.
func TestACommandIsAnsweredInTheConsole(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.held.chat.MessageID = 11
	f.held.chat.ChatID = 102

	if err := fleet(context.Background(), f.held.chat); err != nil {
		t.Fatalf("fleet: %v", err)
	}

	if sent := len(f.held.sender.sent); sent != 1 {
		t.Fatalf("%d messages were posted for the first screen, want 1", sent)
	}

	first := f.held.sender.posted[0]

	if err := jobs(context.Background(), f.held.chat); err != nil {
		t.Fatalf("jobs: %v", err)
	}

	if sent := len(f.held.sender.sent); sent != 1 {
		t.Fatalf("%d messages were posted, want the one the console already is", sent)
	}

	if edits := len(f.held.sender.edits); edits != 1 {
		t.Fatalf("%d edits were made, want one: the second command edits the console", edits)
	}

	if id := f.held.sender.edits[0].MessageID; id != first {
		t.Fatalf("the second command edited message %d, and the console is %d", id, first)
	}

	if len(f.held.sender.deleted) != 0 {
		t.Fatalf("a screen was deleted, and nothing is deleted any more: %v", f.held.sender.deleted)
	}

	held, known := f.held.chat.Board.View(102, "")
	if !known || held.MessageID != first {
		t.Fatalf("the chat's console is not the message it was posted as: view %+v", held)
	}
}

// TestAPlainMessageIsAnsweredWhereThePersonIsLooking is the operator's complaint from the phone: he
// typed a word at a module he was not sure was alive and read silence.
//
// A word that is not a command is answered with the farm as a message in a one-to-one chat, which means
// a fresh console: one message at the bottom, and the answer it replaces removed. It used to be an edit
// of the console plus a copy of the same farm as a message, which answered nothing and said it twice.
func TestAPlainMessageIsAnsweredWhereThePersonIsLooking(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.held.withPrinter("abc", "PRINTING", pauseCaps...)

	f.runner.handle(context.Background(), commandUpdate(1, 2, "private", "test"))

	first, known := f.store.Doc().ViewFor(102, "")
	if !known || first.Screen != store.ScreenFleet {
		t.Fatalf("a plain message left the console on %+v", first)
	}

	if sent := f.held.sendsIn(102); sent != 1 {
		t.Fatalf("a plain message posted %d messages, want one answer", sent)
	}

	if text, _ := f.held.drawnIn(t, first.MessageID); !strings.Contains(text, "Hermes MK4 — printing") {
		t.Fatalf("the answer to a plain message reads %q", text)
	}

	// The farm moves and a second word draws it again, in a new message, with the old answer removed:
	// the chat holds one answer, at the bottom, whatever it has been asked before.
	f.held.farm.snapshots[0].Job.Progress = printer.Reading[float64]{Value: 71, Known: true}

	f.runner.handle(context.Background(), commandUpdate(2, 2, "private", "still there?"))

	second, _ := f.store.Doc().ViewFor(102, "")

	if second.MessageID == first.MessageID {
		t.Fatalf("the second answer was drawn in message %d, above the message the person sent", first.MessageID)
	}

	removed := false

	for _, id := range f.held.sender.deleted {
		if id == first.MessageID {
			removed = true
		}
	}

	if !removed {
		t.Fatalf("the answer the second word replaced was left behind: deleted %v", f.held.sender.deleted)
	}

	if text, _ := f.held.drawnIn(t, second.MessageID); !strings.Contains(text, "71%") {
		t.Fatalf("the second answer reads %q, and the printer is at 71 percent", text)
	}
}

// TestAPlainWordInAGroupIsAnsweredInTheConsole holds the other half of that decision: a
// group carrying ordinary conversation gets the console refreshed and no message of its
// own, so a chat of people does not collect a screen per word.
func TestAPlainWordInAGroupIsAnsweredInTheConsole(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.held.withPrinter("abc", "PRINTING", pauseCaps...)

	f.runner.handle(context.Background(), commandUpdate(1, 2, "group", "test"))

	view, known := f.store.Doc().ViewFor(-102, "")
	if !known || view.Screen != store.ScreenFleet {
		t.Fatalf("a plain message left the group's console on %+v", view)
	}

	if sent := f.held.sendsIn(-102); sent != 1 {
		t.Fatalf("a word in a group posted %d messages, want the console alone", sent)
	}
}

// TestACommandInAPrivateChatIsAnsweredAtTheBottom is the operator's chat log: /fleet,
// /start, /jobs, /alerts and /help in a row and nothing to show for it. Every one of them
// was handled and every one was an edit of a console as old as the conversation, which is
// above the message he had just sent and which Telegram announces to nobody.
//
// A one-to-one chat is answered with a new message, and the console it replaces is
// removed, so the conversation still holds exactly one.
func TestACommandInAPrivateChatIsAnsweredAtTheBottom(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.runner.handle(context.Background(), commandUpdate(1, 2, "private", "/help"))

	first, known := f.store.Doc().ViewFor(102, "")
	if !known {
		t.Fatal("a command left the chat with no console at all")
	}

	f.runner.handle(context.Background(), commandUpdate(2, 2, "private", "/help"))

	second, _ := f.store.Doc().ViewFor(102, "")

	if second.MessageID == first.MessageID {
		t.Fatalf("the second answer was drawn into message %d, which sits above the message the person sent", first.MessageID)
	}

	removed := false

	for _, id := range f.held.sender.deleted {
		if id == first.MessageID {
			removed = true
		}
	}

	if !removed {
		t.Fatalf("the console %d was left behind: the chat deleted %v", first.MessageID, f.held.sender.deleted)
	}

	if text := f.held.lastSentIn(t, 102); !strings.Contains(text, "/fleet") {
		t.Fatalf("the answer reads %q, and it is the help screen", text)
	}
}

// TestACommandInAGroupEditsTheConsole holds the other half of that rule: a group's console
// is a board everybody reads in place, so it is edited and nothing is posted or deleted.
func TestACommandInAGroupEditsTheConsole(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.runner.handle(context.Background(), commandUpdate(1, 2, "group", "/help"))

	first, known := f.store.Doc().ViewFor(-102, "")
	if !known {
		t.Fatal("a command in a group left it with no console")
	}

	f.runner.handle(context.Background(), commandUpdate(2, 2, "group", "/help"))

	second, _ := f.store.Doc().ViewFor(-102, "")

	if second.MessageID != first.MessageID {
		t.Fatalf("a group's console moved from message %d to %d", first.MessageID, second.MessageID)
	}

	if len(f.held.sender.deleted) != 0 {
		t.Fatalf("a group's console deleted %v, and a group keeps its board in place", f.held.sender.deleted)
	}
}

// TestAPressThatDrawsTheFleetInAPrivateChatIsAnsweredAtTheBottom holds the same rule for a
// button: "Farm" on a card asks for a screen that belongs to the console, and in a
// one-to-one chat an edit of the console is an answer nobody sees.
func TestAPressThatDrawsTheFleetInAPrivateChatIsAnsweredAtTheBottom(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.held.withPrinter("abc", "PRINTING", pauseCaps...)

	f.runner.handle(context.Background(), commandUpdate(1, 2, "private", "/help"))

	first, known := f.store.Doc().ViewFor(102, "")
	if !known {
		t.Fatal("the chat holds no console to press from")
	}

	f.runner.pressed(context.Background(), &telegram.CallbackQuery{
		ID:   "press-1",
		From: telegram.User{ID: 2, FirstName: "Dana"},
		Message: &telegram.Message{
			MessageID: first.MessageID,
			Chat:      telegram.Chat{ID: 102, Type: "private"},
		},
		Data: "fl",
	})

	second, _ := f.store.Doc().ViewFor(102, "")

	if second.MessageID == first.MessageID {
		t.Fatalf("the farm was drawn into message %d, above the person pressing", first.MessageID)
	}

	if text := f.held.lastSentIn(t, 102); !strings.Contains(text, "printing") {
		t.Fatalf("the screen the press drew reads %q", text)
	}
}

// TestABotsMessageIsNotAPerson is the operator's report from the chat: he was told that
// "Hermes MK4 (@hermes_3dprinter_bot)" wanted into Robs Home, a join request was recorded
// for the bot's own id, and the bot answered itself. The update carried is_bot on its
// sender and the module never looked at it.
//
// A bot is not a person, and the door is for people: nothing is recorded, nothing is
// answered, and no screen is drawn.
func TestABotsMessageIsNotAPerson(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.runner.handle(context.Background(), telegram.Update{
		UpdateID: 7,
		Message: &telegram.Message{
			MessageID: 20,
			From: &telegram.User{
				ID:        6050591659,
				IsBot:     true,
				FirstName: "Hermes MK4",
				Username:  "hermes_3dprinter_bot",
			},
			Chat: telegram.Chat{ID: 102, Type: "private"},
			Text: "hello",
		},
	})

	if held := f.store.Doc().PendingRequests(time.Now().UTC()); len(held) != 0 {
		t.Fatalf("a bot was recorded as waiting to be let in: %+v", held)
	}

	if sent := f.held.sendsIn(102); sent != 0 {
		t.Fatalf("a message from a bot was answered with %d messages", sent)
	}

	if _, known := f.store.Doc().ViewFor(102, ""); known {
		t.Fatal("a message from a bot drew a console")
	}
}

// TestAPressFromABotIsIgnored is the same rule for a button: a press this module never
// offered, arriving from a bot, is not a person asking for anything.
func TestAPressFromABotIsIgnored(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	f.runner.pressed(context.Background(), &telegram.CallbackQuery{
		ID:   "press-bot",
		From: telegram.User{ID: 6050591659, IsBot: true, FirstName: "Hermes MK4"},
		Message: &telegram.Message{
			MessageID: 5,
			Chat:      telegram.Chat{ID: 102, Type: "private"},
		},
		Data: "fl",
	})

	if answers := f.held.sender.answered(); len(answers) != 0 {
		t.Fatalf("a press from a bot was answered: %+v", answers)
	}

	if _, known := f.store.Doc().ViewFor(102, ""); known {
		t.Fatal("a press from a bot drew a screen")
	}
}

// TestAPlainMessageFromAStrangerDrawsNothing holds the other half: a message that is not
// a command from somebody off the list is the door and nothing else, so refreshing the
// fleet never becomes a way into the chat for a stranger.
func TestAPlainMessageFromAStrangerDrawsNothing(t *testing.T) {
	f := newFixture(t, []telegram.Update{commandUpdate(1, 9, "private", "test")})

	stop := f.run(t)
	defer stop()

	waitFor(t, "the stranger to be recorded as waiting", 3*time.Second, func() bool {
		return len(f.store.Doc().PendingRequests(time.Now().UTC())) == 1
	})

	if _, known := f.store.Doc().ViewFor(109, ""); known {
		t.Fatal("a stranger's message drew a console")
	}
}

// TestTheSeedWritesTheFirstAdminOnce is the settings-then-store rule: admin_user_id
// names the person who can admit everybody else, and once written the store is the
// editor — a restart must not bring back an admin somebody removed.
func TestTheSeedWritesTheFirstAdminOnce(t *testing.T) {
	f := newFixture(t)

	if err := f.auth.Seed(2); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if !f.auth.Admin(2) {
		t.Fatal("the first admin was not written")
	}

	if err := f.auth.RemoveMember(2, 2); err == nil {
		t.Fatal("the only admin was removed")
	}

	if err := f.auth.Seed(2); err != nil {
		t.Fatalf("seed again: %v", err)
	}

	if !f.auth.Admin(2) {
		t.Fatal("a second start dropped the admin it had already written")
	}
}

// TestAMemberCanBeRemovedAndIsRefusedOnTheNextMessage is the live re-check: no
// cached allowlist stands between a removal and the next message from that person.
func TestAMemberCanBeRemovedAndIsRefusedOnTheNextMessage(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	if err := f.auth.AddMember(3, "Robin", store.RoleMember, 2); err != nil {
		t.Fatalf("add: %v", err)
	}

	if err := f.auth.RemoveMember(3, 2); err != nil {
		t.Fatalf("remove: %v", err)
	}

	f.runner.handle(context.Background(), fleetUpdate(1, 3, "private"))

	if _, known := f.store.Doc().RequestByID(3); !known {
		t.Fatal("a removed person was not sent to the door")
	}
}
