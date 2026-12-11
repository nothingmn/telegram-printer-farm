package bot

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// The long poll's defaults.
const (
	// DefaultPollTimeout is how long one getUpdates call may be held open by the
	// server, in seconds. Telegram answers at once when something arrives, so
	// this is the longest silence one request covers, not a wait. The reference
	// states no maximum; in practice the server ends the hold at about fifty
	// seconds, and the client's own deadline sits above this number.
	DefaultPollTimeout = 50

	// DefaultLimit is how many updates one poll may answer. Telegram's ceiling is
	// 100, and a batch is handled update by update with the offset written after
	// each.
	DefaultLimit = 100
)

// The backoff a failing poll waits: one second, doubling, half a minute at most.
const (
	pollBackoffFloor = time.Second
	pollBackoffCap   = 30 * time.Second
)

// allowedUpdates narrows the queue to the two update kinds this bot handles, so
// edits, joins and reactions never fill it.
//
//nolint:gochecknoglobals // a closed list read when the poll opens.
var allowedUpdates = []string{"message", "callback_query"}

// Telegram is the part of the client the poll loop uses. *telegram.Client
// satisfies it.
type Telegram interface {
	GetUpdates(ctx context.Context, params telegram.GetUpdatesParams) ([]telegram.Update, error)
	SetMyCommands(ctx context.Context, commands []telegram.BotCommand) error
}

// Offsets is where the long poll's place is kept. *store.Store satisfies it.
//
// A nil Offsets is a module with no writable directory: it polls and remembers the
// place in memory, which means a restart may see the last hundred updates again.
// This runner dedupes those by update id, so the cost is a poll of old messages
// rather than a command run twice.
type Offsets interface {
	NextOffset() int64
	LastHandled() int64
	SetOffset(next, handled int64) error
}

// RunnerOptions is how the poll loop is built.
type RunnerOptions struct {
	// PollTimeout is the long poll's own timeout in seconds.
	PollTimeout int
	// Limit is how many updates one poll may answer.
	Limit int
	// Now is the clock. Nil takes time.Now.
	Now func() time.Time
	// Logf takes one line per transition. Nil logs nothing.
	Logf func(format string, args ...any)
}

// Wire is everything the loop answers with, gathered in one value so the runner's
// own fields stay the loop's state.
type Wire struct {
	Telegram   Telegram
	Queue      Queue
	Client     Sender
	Registry   *Registry
	Authorizer *Authorizer
	Board      *Board
	Farm       Printers
	Guard      *Guard
	Door       *Door
	Control    *Control
	Profiles   *Profile
	// Outstanding is what this process remembers about the verbs it has sent, shared
	// with the repainter so that a card and the wait behind it are one memory. It may
	// be nil, and a runner built without one draws cards that wait for nothing.
	Outstanding *Outstanding
	FarmName    string
	Offsets     Offsets
}

// Health is what the status route says about the conversation.
type Health struct {
	Polling      bool       `json:"polling"`
	Persisted    bool       `json:"offset_persisted"`
	NextOffset   int64      `json:"next_offset"`
	LastHandled  int64      `json:"last_handled"`
	LastPollAt   time.Time  `json:"last_poll_at,omitempty"`
	LastUpdateAt time.Time  `json:"last_update_at,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	Commands     int        `json:"commands"`
	PollFailing  bool       `json:"poll_failing"`
	Since        *time.Time `json:"failing_since,omitempty"`
}

// Runner is the long poll: it asks Telegram what happened, hands each update to a
// command or a button, and records where it has reached.
//
// # Why this is its own goroutine
//
// A long poll is a request held open for up to fifty seconds. It runs here, off
// the wire goroutine that answers the host's liveness ping and off the
// subscription callback that folds printer telemetry, so neither waits on
// somebody else's server.
//
// # Why the offset is written after handling and not before
//
// Telegram confirms every update below the offset it is asked with. Writing the
// new offset first would mean a crash between the write and the command drops that
// command for ever; writing it after means a crash repeats it, and a repeat is
// answered by the last handled id the store also holds. A dropped "stop" and a
// repeated "stop" are both wrong, but only one of them can be detected, so this is
// the one that is: at-least-once with a dedupe, never at-most-once by accident.
type Runner struct {
	telegram    Telegram
	queue       Queue
	client      Sender
	registry    *Registry
	auth        *Authorizer
	board       *Board
	farm        Printers
	guard       *Guard
	door        *Door
	control     *Control
	profiles    *Profile
	pendings    *Pendings
	outstanding *Outstanding
	farmName    string
	offsets     Offsets
	now         func() time.Time
	logf        func(format string, args ...any)

	pollTimeout int
	limit       int

	mu           sync.Mutex
	next         int64
	last         int64
	polling      bool
	failing      bool
	failingSince time.Time
	lastPollAt   time.Time
	lastUpdateAt time.Time
	lastError    string
}

// NewRunner builds the poll loop.
func NewRunner(options RunnerOptions, wire Wire) *Runner {
	if options.PollTimeout <= 0 {
		options.PollTimeout = DefaultPollTimeout
	}

	if options.Limit <= 0 {
		options.Limit = DefaultLimit
	}

	if options.Now == nil {
		options.Now = time.Now
	}

	if options.Logf == nil {
		options.Logf = func(string, ...any) {}
	}

	runner := &Runner{
		telegram:    wire.Telegram,
		queue:       wire.Queue,
		client:      wire.Client,
		registry:    wire.Registry,
		auth:        wire.Authorizer,
		board:       wire.Board,
		farm:        wire.Farm,
		guard:       wire.Guard,
		door:        wire.Door,
		control:     wire.Control,
		profiles:    wire.Profiles,
		pendings:    NewPendings(),
		outstanding: wire.Outstanding,
		farmName:    wire.FarmName,
		offsets:     wire.Offsets,
		now:         options.Now,
		logf:        options.Logf,
		pollTimeout: options.PollTimeout,
		limit:       options.Limit,
	}

	if wire.Offsets != nil {
		runner.next = wire.Offsets.NextOffset()
		runner.last = wire.Offsets.LastHandled()
	}

	return runner
}

// Run polls until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	// The menu is published once per start: a change to it is a new release and a
	// restart, and Telegram keeps what it was told.
	r.publishMenu(ctx)

	wait := pollBackoffFloor

	for {
		if ctx.Err() != nil {
			return
		}

		updates, err := r.telegram.GetUpdates(ctx, telegram.GetUpdatesParams{
			Offset:         r.offset(),
			Timeout:        r.pollTimeout,
			Limit:          r.limit,
			AllowedUpdates: allowedUpdates,
		})

		if err != nil {
			if ctx.Err() != nil {
				return
			}

			r.fail(err)

			if !sleep(ctx, wait) {
				return
			}

			wait *= 2
			if wait > pollBackoffCap {
				wait = pollBackoffCap
			}

			continue
		}

		wait = pollBackoffFloor

		r.succeeded()

		for _, update := range updates {
			if update.UpdateID <= r.handled() {
				// Telegram hands over an update twice after a restart, or after a
				// batch was acknowledged but not finished. Acting on it twice is
				// how a stop becomes two stops.
				continue
			}

			r.handle(ctx, update)
			r.advance(update.UpdateID)
		}
	}
}

// publishMenu tells Telegram what the registry holds, so a slash shows the menu.
// It is best effort: a bot that cannot publish its menu can still answer commands,
// and a start that refused over it would be a module that is off because somebody
// else's API hiccuped.
func (r *Runner) publishMenu(ctx context.Context) {
	menu := r.registry.Menu()
	if len(menu) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if err := r.telegram.SetMyCommands(ctx, menu); err != nil {
		r.logf("the command menu was not published: %v", err)

		return
	}

	r.logf("published a command menu of %s", plural(len(menu), "command"))
}

// handle answers one update.
func (r *Runner) handle(ctx context.Context, update telegram.Update) {
	if press := update.CallbackQuery; press != nil {
		r.pressed(ctx, press)

		return
	}

	message := update.Message
	if message == nil {
		return
	}

	r.mu.Lock()
	r.lastUpdateAt = r.now()
	r.mu.Unlock()

	user := userOf(message)

	// A bot is not a person, and the door is for people.
	//
	// Telegram carries is_bot on every sender and this module ignored it, so an update
	// that claimed to come from this very bot was treated as a stranger asking to be let
	// in: the operator's own chat was told that Hermes MK4 wanted entry to Robs Home, a
	// join request was recorded in the store for the bot's own id, and the bot answered
	// itself. Whatever put a bot-authored message on the wire, no answer to it is right,
	// so it is dropped here and named in the log in case it comes back.
	if user.ID == 0 || user.IsBot {
		r.logf("update %d from chat %d was dropped: its sender is a bot (%d, %s), and a bot is not a person",
			update.UpdateID, message.Chat.ID, user.ID, displayName(user))

		return
	}

	// What Telegram says about a person is fresher than anything the store holds,
	// so it is recorded as it arrives. It is silent about anybody the allowlist does
	// not hold: a stranger's name belongs to the door, not to the list.
	r.profiles.Learn(user)

	if !strings.HasPrefix(strings.TrimSpace(message.Text), "/") {
		// A chat the bot was added to for notifications carries ordinary
		// conversation, and answering it would be a bot that talks to itself in a
		// group. A stranger is still a stranger, though: their message is the door,
		// and the admins hear about it.
		if !r.auth.Allowed(user.ID) {
			r.askToJoin(message, user)

			return
		}

		// Somebody on the list who said something that is not a command gets the fleet
		// drawn in the console.
		r.refreshFleet(message, user)

		return
	}

	name, args := splitCommand(message.Text)

	if !r.auth.Allowed(user.ID) {
		r.askToJoin(message, user)

		return
	}

	person, _ := r.auth.Person(user.ID)

	chat := r.chatOf(message.Chat.ID, message.MessageID, user, args)
	chat.Person = person

	// A command typed into a one-to-one chat is answered at the bottom of it. An edit of
	// the console lands on a message as old as the conversation, and Telegram tells
	// nobody when one changes — the operator typed /help and read nothing at all while
	// the module was drawing help three screens up.
	chat.Fresh = message.Chat.Type == "private"

	// An admin decides where this bot speaks: a chat is an audience for every
	// notification, and a member's private chat is not the farm's noticeboard. So the
	// binding is the admin's act, not any allowed person's.
	if person.IsAdmin() {
		r.bindChat(message.Chat)
	}

	command, known := r.registry.Lookup(name)
	if !known {
		if err := unknownCommand(chat, name); err != nil {
			r.logf("the answer to /%s in chat %d was not queued: %v", name, message.Chat.ID, err)
		}

		return
	}

	if err := command.Run(ctx, chat); err != nil {
		r.logf("/%s from chat %d did not work: %v", name, message.Chat.ID, err)

		if sayErr := chat.Say("That did not work. The module's log has the reason."); sayErr != nil {
			r.logf("the refusal to chat %d was not queued: %v", message.Chat.ID, sayErr)
		}
	}
}

// refreshFleet answers a message that is not a command by drawing the fleet in the
// chat's console.
//
// Silence here read as a broken bot. The operator typed a stray word at a module he was
// not sure was alive and got nothing at all back, which is indistinguishable from a
// process that has fallen over — so the answer is the farm as it stands, drawn into the
// one console message the chat already holds. It is an edit of that message rather than a
// new message, so a group carrying ordinary conversation does not collect a screen per
// word, and whoever typed it sees the state of every printer without knowing a command.
func (r *Runner) refreshFleet(message *telegram.Message, user telegram.User) {
	if r.farm == nil || r.board == nil {
		return
	}

	person, _ := r.auth.Person(user.ID)

	chat := r.chatOf(message.Chat.ID, message.MessageID, user, nil)
	chat.Person = person

	if err := fleet(context.Background(), chat); err != nil {
		r.logf("a message in chat %d that was not a command drew no fleet: %v", message.Chat.ID, err)

		return
	}

	// A private chat is a person talking to this bot, and a word that is not a command
	// is them asking whether it is there. An edit of the console does not answer that:
	// Telegram tells nobody when a message they already hold changes, and the fleet it
	// redraws is usually the fleet that was already on screen — so the operator typed
	// "hi" at a live module and read silence. A group keeps the edit alone, because a
	// group carrying ordinary conversation must not collect a message per word.
	if message.Chat.Type == "private" {
		if err := chat.Say(fleetAnswer(chat)); err != nil {
			r.logf("the answer to chat %d was not queued: %v", message.Chat.ID, err)
		}
	}

	r.logf("chat %d said something that was not a command, and the fleet was refreshed there",
		message.Chat.ID)
}

// askToJoin runs the door for a message from somebody the allowlist does not hold.
//
// The person hears about it in a private chat and nowhere else: a bot that
// answers a stranger in a group is a bot talking in public, and the group is full
// of people who did not ask. The admins hear about it wherever they are reachable,
// which the door says out loud when it is nowhere.
func (r *Runner) askToJoin(message *telegram.Message, user telegram.User) {
	said := ""

	if r.door != nil {
		said = r.door.Ask(user, message.Chat)
	}

	r.logf("user %d (%s) is not on the list and messaged chat %d", user.ID, displayName(user), message.Chat.ID)

	if message.Chat.Type == "private" && said != "" {
		if err := r.say(message.Chat.ID, said); err != nil {
			r.logf("the answer to a stranger in chat %d was not queued: %v", message.Chat.ID, err)
		}
	}
}

// bindChat records a chat the bot was spoken to in as one it speaks in.
//
// Its caller decides who may bind, and that is an admin: a chat is an audience for
// every notification, so where this bot speaks is a decision about the farm and not
// a thing any allowed person's private chat becomes. A press binds too, for the same
// reason a command does and under the same rule. A chat is an audience, not a
// permission; who may command the bot is the allowlist of people, and nothing here
// touches it.
//
// This used to run only on /start and only in a group, and a live install showed
// what that cost: a farmer who only ever talked to the bot privately registered no
// chat at all, so every notification had nobody to go to and the events were
// marked done anyway. A noticeboard nobody was ever subscribed to.
func (r *Runner) bindChat(chat telegram.Chat) {
	if chat.ID == 0 {
		return
	}

	added, err := r.auth.BindChat(chat.ID, chat.Title, chat.Type)
	if err != nil {
		r.logf("chat %d could not be recorded as the farm's chat: %v", chat.ID, err)

		return
	}

	if added {
		r.logf("chat %d (%s) is now a chat this bot speaks in; its board and notifications live here",
			chat.ID, chat.Name())
	}
}

// chatOf builds the context one message is answered in.
func (r *Runner) chatOf(chatID, messageID int64, user telegram.User, args []string) *Chat {
	return &Chat{
		ChatID:      chatID,
		MessageID:   messageID,
		User:        user,
		Args:        args,
		FarmName:    r.farmName,
		Farm:        r.farm,
		Queue:       r.queue,
		Client:      r.client,
		Guard:       r.guard,
		Board:       r.board,
		Door:        r.door,
		Control:     r.control,
		Profiles:    r.profiles,
		Pendings:    r.pendings,
		Outstanding: r.outstanding,
		Store:       r.store(),
		Now:         r.now().UTC(),
		Logf:        r.logf,
	}
}

// store is the document behind the authorizer, for the handlers that write one.
func (r *Runner) store() *store.Store {
	if r.auth == nil {
		return nil
	}

	return r.auth.store
}

// say enqueues one plain message.
func (r *Runner) say(chatID int64, text string) error {
	return r.queue.Enqueue(chatID, func(ctx context.Context) (telegram.Message, error) {
		return r.client.SendMessage(ctx, telegram.SendMessageParams{ChatID: chatID, Text: text})
	})
}

// advance records that one update has been handled, in memory and then on disk.
func (r *Runner) advance(id int64) {
	r.mu.Lock()
	r.next = id + 1
	r.last = id
	r.mu.Unlock()

	if r.offsets == nil {
		return
	}

	if err := r.offsets.SetOffset(id+1, id); err != nil {
		// The in-memory place still holds for this process; what is lost is the
		// restart's place, and saying so once is the whole of what can be done.
		r.logf("the poll's place could not be saved: %v", err)
	}
}

// offset is what to ask for.
func (r *Runner) offset() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.next
}

// handled is the highest update id this process has finished.
func (r *Runner) handled() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.last
}

// succeeded records a poll that worked.
func (r *Runner) succeeded() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.lastPollAt = r.now()
	r.polling = true

	if r.failing {
		r.failing = false
		r.lastError = ""
		r.logf("polling works again")
	}
}

// fail records a poll that did not, once per new reason.
func (r *Runner) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.polling = false

	text := err.Error()
	if r.failing && text == r.lastError {
		return
	}

	if !r.failing {
		r.failing = true
		r.failingSince = r.now()
	}

	r.lastError = text

	r.logf("%s", text)
}

// Health is what the status route answers about the conversation.
func (r *Runner) Health() Health {
	r.mu.Lock()
	defer r.mu.Unlock()

	health := Health{
		Polling:      r.polling,
		Persisted:    r.offsets != nil,
		NextOffset:   r.next,
		LastHandled:  r.last,
		LastPollAt:   r.lastPollAt,
		LastUpdateAt: r.lastUpdateAt,
		LastError:    r.lastError,
		Commands:     len(r.registry.List()),
		PollFailing:  r.failing,
	}

	if r.failing {
		since := r.failingSince
		health.Since = &since
	}

	return health
}

// splitCommand reads "/fleet@my_bot extra words" as "fleet" and the words after
// it. The @name Telegram appends in a group chat is stripped: the same command
// typed in a group arrives addressed to the bot, and a bot that did not strip it
// would answer "I do not know /fleet@my_bot".
func splitCommand(text string) (string, []string) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", nil
	}

	name := strings.TrimPrefix(fields[0], "/")
	if at := strings.IndexByte(name, '@'); at >= 0 {
		name = name[:at]
	}

	return strings.ToLower(name), fields[1:]
}

// userOf is who sent a message, and the zero user for one Telegram sent without a
// sender.
func userOf(message *telegram.Message) telegram.User {
	if message.From == nil {
		return telegram.User{}
	}

	return *message.From
}

// sleep waits, and answers false when the context ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
