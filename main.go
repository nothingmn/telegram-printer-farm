// Command telegram-printer-farm is a Prusa Connect module that watches every
// printer the Connect instance knows and reports the farm to a Telegram group.
//
// # What it is
//
// A service module: this process, and nothing else. It draws nothing in the app,
// serves a small route surface, and does its real work on three goroutines the host
// never sees — a subscription to the fleet's telemetry, a subscription to its
// durable events, and a long poll against Telegram.
//
// # The routes
//
//	GET    /status        the farm as this module holds it, and what the bot is doing
//	GET    /people        who may talk to the bot, and who is waiting
//	POST   /people        allow one person, by numeric user id
//	DELETE /people/{id}   stop allowing one person
//	GET    /chats         the chats the bot speaks in
//	POST   /chats         record one chat the bot speaks in
//	DELETE /chats/{id}    stop the bot speaking in one chat
//
// The paths are relative to the mount, so a caller reaches /status at
// /api/v1/modules/com.github.aux.nothingmn.telegram-printer-farm/status. Every read
// answers for the person the host authorized: printers the caller may not see are
// absent rather than empty, and a host that cannot answer is a refusal.
//
// # Settings
//
// module.yaml declares every setting this module reads: the bot's token, the first
// admin's numeric user id, the farm's name and how often the fleet is read. The host
// merges the operator's config block over them and sends the result on
// plugin.configure before the first request arrives. Nothing here reads an
// environment variable: a setting an operator cannot see in the manifest is a
// setting nobody can find.
//
// # The store
//
// The allowlist, the join requests waiting on an admin, the console and the card of
// every printer a chat has seen, the getUpdates offset, the bus cursor, the stop
// confirmations and the news that has been written down and not yet drawn live in this
// module's own store, in the directory the operator's data grant names — not in the
// settings, because they change while the module runs and a settings save restarts it.
// Every route that changes the store writes it or refuses; see api.go and
// internal/store.
//
// # Errors
//
// faults.go lists every error code of this module. The module answers a request it
// cannot serve with one of those codes and its English title, and never with a
// sentence alone, because a caller cannot check one.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/extension"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/prusa3d/prusa-connect/sdk/wire"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"

	"github.com/nothingmn/telegram-printer-farm/internal/bot"
	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/fleet"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// What this child reports when the host asks it what it is. The name is the
// manifest's, and the version must equal module.yaml's exactly: the host compares
// the two as strings, so a prerelease suffix in either one installs a module that
// never starts.
const (
	name    = "telegram-printer-farm"
	release = extension.Version("0.4.7")
)

// DefaultFarmName is the name the board and every message use when the operator
// sets none. It is module.yaml's default for farm_name, and the two are the same
// words on purpose.
const DefaultFarmName = "Printer farm"

// held is the settings this module is running on. It is an atomic value because
// plugin.configure is answered on the wire goroutine and the routes are served on
// others.
//
//nolint:gochecknoglobals // the one piece of state a module has.
var held atomic.Pointer[Settings]

// settings is what this module is running on: what the host sent, or the defaults
// this code holds when the host sent nothing.
func settings() Settings {
	if current := held.Load(); current != nil {
		return *current
	}

	return Settings{FarmName: DefaultFarmName, ReadEvery: defaultReadEvery, AdminUserID: defaultAdminID}
}

// openAPI is the fragment describing the routes, with every path relative to the
// mount. The host holds it to routesapi.ParseFragment at launch and serves it
// rebased under the namespace.
//
//go:embed openapi.json
var openAPI []byte

// The process's session halves and the context everything watches on. They are
// written once in run, before the wire can carry a call.
//
//nolint:gochecknoglobals // the session a module runs inside, by design.
var (
	session      *wirerpc.Conn
	fleetClient  *deviceapi.Client
	accessClient *accessapi.Client
	sessionCtx   context.Context
)

// running is what a start built. It is nil before plugin.configure and after a
// stop, which is a state every route answers for rather than assumes away.
//
//nolint:gochecknoglobals // one process, one start.
var running atomic.Pointer[app]

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}

// run writes the handshake line and then serves frames until the host closes the
// channel.
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	sessionCtx = ctx

	// Whatever ends the session, the watch is stopped and waited for, so a queue
	// with messages in it is not abandoned mid-send and the store is not written by
	// a goroutine the process is leaving.
	defer func() {
		if current := running.Swap(nil); current != nil {
			current.stop()
		}
	}()

	line, err := wire.Handshake{
		Protocol: wire.ProtocolMajor,
		MinMinor: wire.MinMinor,
		MaxMinor: wire.MaxMinor,
		Address:  wire.StdioAddress,
	}.Line()
	if err != nil {
		return fmt.Errorf("render the handshake: %w", err)
	}

	if _, err = os.Stdout.WriteString(line); err != nil {
		return fmt.Errorf("write the handshake: %w", err)
	}

	// The method set is filled in after the connection exists, because the fleet
	// client and the subscription opener are built from it and a module that names
	// no configure is never configured.
	serves := wirerpc.Methods{}

	conn, err := wirerpc.NewConn(stdio{}, wirerpc.Options{Role: wirerpc.RoleChild, Methods: serves})
	if err != nil {
		return fmt.Errorf("build the session: %w", err)
	}

	session = conn
	fleetClient = deviceapi.NewClient(conn)
	accessClient = accessapi.NewClient(conn)

	for method, handler := range methods() {
		serves[method] = handler
	}

	// The pid is here because the host's log is the only place a person sees this
	// process. Nothing on the wire carries it.
	logf("%s %s is serving on stdio as pid %d", name, release, os.Getpid())

	if err = conn.Serve(ctx); err != nil {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

// methods is the lifecycle set every child answers, plus the one call that carries
// this module's own HTTP surface.
func methods() wirerpc.Methods {
	return wirerpc.Methods{
		wirerpc.MethodInfo: func(context.Context, wirerpc.Call) (any, error) {
			return routesapi.Describe(
				wirerpc.Info{
					Name:     name,
					Version:  release,
					Contract: wirerpc.Contract,
					// Naming the call is what asks the host for the settings. A
					// module that names none is never configured.
					Serves: []wirerpc.Method{wirerpc.MethodConfigure},
				}, openAPI)
		},
		// The settings and grants the host sends once before the first request.
		wirerpc.MethodConfigure: wirerpc.ConfigureGranted(configure),
		// The host is stopping this module. The watchers are cancelled and waited
		// for here rather than abandoned.
		wirerpc.MethodShutdown: func(context.Context, wirerpc.Call) (any, error) {
			logf("%s was asked to stop", name)

			if current := running.Swap(nil); current != nil {
				current.stop()
			}

			return nil, nil
		},
		routesapi.MethodServe: routesapi.Serve(routes()),
	}
}

// configure turns one settings block into one running module.
//
// It makes no network call and sends nothing: a start that reached Telegram from
// here would be a configure the host waits on, and the host waits ten seconds. The
// clients are built here and their goroutines do the talking.
func configure(_ context.Context, sent Settings, grants wirerpc.Grants) error {
	sent = sent.withDefaults()

	if err := sent.check(); err != nil {
		return err
	}

	held.Store(&sent)

	if previous := running.Swap(nil); previous != nil {
		previous.stop()
	}

	next, err := start(sent, grants)
	if err != nil {
		return err
	}

	running.Store(next)

	return nil
}

// app is one start: everything a running module holds, and the one call that ends
// it.
type app struct {
	settings    Settings
	store       *store.Store
	feed        *printer.Feed
	watch       *fleet.Watcher
	events      *events.Watcher
	hands       *fleet.Hands
	client      *telegram.Client
	queue       *telegram.Queue
	runner      *bot.Runner
	auth        *bot.Authorizer
	guard       *bot.Guard
	board       *bot.Board
	door        *bot.Door
	control     *bot.Control
	outstanding *bot.Outstanding
	profiles    *bot.Profile
	repaint     *bot.Repainter
	notifier    *notify.Notifier
	registry    *bot.Registry
	startedAt   time.Time

	cancel context.CancelFunc
	done   chan struct{}
	wg     sync.WaitGroup

	// quiet is when this process last told the chats a printer had stopped reporting,
	// for a module the operator granted no writable directory. With a store, the ledger
	// there is the record and this is left alone.
	quietMu sync.Mutex
	quiet   map[string]time.Time
	back    map[string]time.Time
}

// start builds one running module and starts its goroutines.
func start(sent Settings, grants wirerpc.Grants) (*app, error) {
	next := &app{
		settings:  sent,
		startedAt: time.Now(),
		done:      make(chan struct{}),
		quiet:     map[string]time.Time{},
		back:      map[string]time.Time{},
	}

	st, err := store.Open(grants.Data)
	switch {
	case errors.Is(err, store.ErrNoDirectory):
		// A real deployment, not a test case: the module runs, says so once, and
		// refuses every write because there is nowhere to keep one.
		logf("no data directory was granted: nobody can be let in, the board is a new message each time, and every write route refuses")
	case err != nil:
		// A document from a newer release, or one this release cannot read. The
		// process must not start on a document it does not understand.
		return nil, fmt.Errorf("open the store: %w", err)
	default:
		next.store = st
		logf("the store is %s (schema version %d)", st.Path(), st.Doc().SchemaVersion)

		// An install that removed somebody under an earlier release still holds their
		// private chat, their board and anything waiting for them: removal did not
		// clean up after itself until this release. One idempotent pass fixes them.
		pruned := 0

		if err := st.Update(func(doc *store.Document) error {
			pruned = doc.PruneRemoved()

			return nil
		}); err != nil {
			logf("the chats of people removed by an earlier release could not be pruned: %v", err)
		} else if pruned > 0 {
			logf("%d chat(s) left behind by people removed under an earlier release were dropped", pruned)
		}
	}

	next.guard, err = bot.LoadGuard()
	if err != nil {
		return nil, err
	}

	readEvery, err := sent.readEvery()
	if err != nil {
		return nil, err
	}

	next.feed, err = printer.NewFeed(session, fleetClient, printer.Options{
		ReadEvery: readEvery,
		HeardAt:   heardAt(next.store),
	})
	if err != nil {
		return nil, err
	}

	next.hands = fleet.NewHands(next.feed, fleetClient)

	ctx, cancel := context.WithCancel(sessionCtx)
	next.cancel = cancel

	// The authorizer and the board are built even with the bot off: the routes
	// answer for them, and a route that answered "nobody" because a pointer was nil
	// would be indistinguishable from a farm nobody bound.
	next.auth = bot.NewAuthorizer(next.store, logf)

	adminID, err := sent.admin()
	if err != nil {
		cancel()

		return nil, err
	}

	if err := next.auth.Seed(adminID); err != nil {
		cancel()

		return nil, fmt.Errorf("write the first admin into the store: %w", err)
	}

	if adminID == 0 {
		logf("no admin_user_id is set: the bot answers nobody and cannot let anybody in. Read your numeric id from @userinfobot and set it on the settings page")
	} else {
		logf("the first admin is %d; the allowlist in the module's store is the editor from now on", adminID)
	}

	if sent.botOn() {
		next.client = telegram.New(sent.BotToken, telegram.Options{})
		next.queue = telegram.NewQueue(next.client, telegram.QueueOptions{Logf: logf})
		next.board = bot.NewBoard(next.store, next.queue, next.client, logf)

		// The news that rides above a printer's card is written down in the module's
		// own store, so the board is given the store as the place to read it and to
		// take it away from. An install with no data directory has nowhere to keep a
		// line and draws the card alone.
		if next.store != nil {
			next.board.WithLines(storeLines{next.store})

			// A one-to-one chat is sent its news as messages, so nothing is drawn above the card as
			// well: one event, said once. A group keeps the board's lines, because that is where its
			// news lives.
			next.board.NewsAsMessage = func(chatID int64) bool {
				kind := next.store.Doc().ChatKind(chatID)

				return kind == "" || kind == "private"
			}
		}

		// What this process remembers about the verbs it has sent: the wait a card
		// carries until the printer's own word moves, and, from two readings, whether a
		// machine looks wedged. It is process-local on purpose — a restart says nothing
		// rather than drawing a wait it cannot know — so nothing here is persisted.
		next.outstanding = bot.NewOutstanding()

		// What Telegram says about the people the bot answers: an update carries it,
		// and one getChat fills in anybody whose profile the store never learned.
		// Both are best effort and neither may fail a command.
		next.profiles = bot.NewProfile(next.store, next.client, logf)

		// The question this module asks about itself, per printer: installing
		// grants reading, and control is written on each machine by an
		// administrator. The principal is `sink:` and the instance's name, which
		// is this module's own name in the manifest.
		next.control = bot.NewControl(accessClient, "sink:"+name, logf)

		// The board repaints itself from here: a screen somebody is looking at
		// follows the printer it shows, one edit a second at most and no call at
		// all when the picture has not moved.
		next.repaint = bot.NewRepainter(bot.RepaintOptions{
			Board:       next.board,
			Farm:        next.hands,
			Guard:       next.guard,
			Control:     next.control,
			Outstanding: next.outstanding,
			Store:       next.store,
			FarmName:    sent.FarmName,
			Logf:        logf,
		})

		next.registry = &bot.Registry{}
		if err = bot.Register(next.registry); err != nil {
			cancel()

			return nil, err
		}

		next.door = bot.NewDoor(next.store, next.queue, next.client, next.auth.Admins,
			next.auth.FarmChats, sent.FarmName, logf)

		next.runner = bot.NewRunner(bot.RunnerOptions{Logf: logf}, bot.Wire{
			Telegram:    next.client,
			Queue:       next.queue,
			Client:      next.client,
			Registry:    next.registry,
			Authorizer:  next.auth,
			Board:       next.board,
			Farm:        next.hands,
			Guard:       next.guard,
			Door:        next.door,
			Control:     next.control,
			Profiles:    next.profiles,
			Outstanding: next.outstanding,
			FarmName:    sent.FarmName,
			// A nil *store.Store assigned to this interface is not a nil interface, and the runner
			// would take it for a writable place and call it. A module the operator granted no
			// directory polls and remembers its place in memory, which is what nil says.
			Offsets: offsetsOf(next.store),
		})
	} else {
		logf("no bot_token is set: the Telegram half is off and only the routes answer. Set bot_token on the settings page to switch it on")
	}

	if next.queue != nil {
		// A line is written down in the store before anything is asked to draw it, so
		// one the process died holding is still here at the next start rather than lost
		// with the process. A module with no data directory has nowhere to write one,
		// says so once, and draws the card without the news.
		next.notifier = notify.New(notify.Options{
			Chats:  next.auth.FarmChats,
			Volume: next.volume,
			Muted:  next.muted,
			Code:   bot.Code,
			// The `issues.changed` frame this host publishes carries the dialog's
			// code and no button list, so a needs-you line would name buttons the
			// card then did not draw. The buttons are in the state tree — the same
			// reading the card draws and the press handler answers against — so the
			// sentence is written from there when the frame has none.
			DialogLabels: func(deviceID string) []string {
				snapshot, known := next.feed.Snapshot(deviceID)
				if !known {
					return nil
				}

				return snapshot.Dialogue.Buttons
			},
			Outbox: outboxOf(next.store),
			SpeaksIn: func(chatID int64) bool {
				if next.store == nil {
					return false
				}

				return next.store.Doc().SpeaksIn(chatID)
			},
			// A printer dropping off or coming back is news a person notices only if it
			// arrives as a message: Telegram announces a message and says nothing when a
			// message changes. In a group it stays a line on the board, because a message
			// per printer per wobble is a chat nobody can follow.
			Private: func(chatID int64) bool {
				if next.store == nil {
					return false
				}

				kind := next.store.Doc().ChatKind(chatID)

				// A chat bound before this release recorded no kind. The only rows like that
				// are the private ones those releases were bound from, so an unknown kind is
				// read as one person rather than as a group.
				return kind == "" || kind == "private"
			},
			// SendThen is the queue's notification half: the job is kept, so a full queue
			// discards a repaint to make room for it, and the receipt is what says the message
			// arrived. A message is not a repaint — the next reading cannot recompute it.
			Say: func(chatID int64, text string, receipt func(error)) error {
				return next.queue.SendThen(chatID, text, nil, receipt)
			},
			Logf: logf,
		}, lineNotice{next.repaint})
	}

	var sink events.Sink
	if next.notifier != nil {
		sink = next.notifier.Announce
	}

	sink = next.markChanged(sink)

	next.events = events.NewWatcher(session, cursorOf(next.store), sink, next.catchUp, events.Options{
		Logf: logf,
		Name: next.printerName,
		Seen: next.seenAt,
	})

	next.watch = fleet.NewWatcher(next.feed, fleet.DefaultTick, next.logContact)

	// The reconciled moment is written at every start: it is the from-bound of the
	// one catch-up read, and a start with no cursor begins at the head of the
	// stream rather than replaying what it missed.
	if next.store != nil {
		if err := next.store.SetSeen(time.Now()); err != nil {
			logf("the reconciled moment could not be saved: %v", err)
		}
	}

	next.wg.Add(1)

	go func() {
		defer next.wg.Done()

		if err := next.feed.Run(ctx); err != nil {
			logf("the printer watch ended: %v", err)
		}
	}()

	next.wg.Add(1)

	go func() {
		defer next.wg.Done()

		next.watch.Run(ctx)
	}()

	next.wg.Add(1)

	go func() {
		defer next.wg.Done()

		next.events.Run(ctx)
	}()

	next.wg.Add(1)

	go func() {
		defer next.wg.Done()

		next.problems(ctx)
	}()

	if next.queue != nil {
		next.wg.Add(1)

		go func() {
			defer next.wg.Done()

			next.queue.Run(ctx)
		}()
	}

	if next.runner != nil {
		next.wg.Add(1)

		go func() {
			defer next.wg.Done()

			next.runner.Run(ctx)
		}()
	}

	// Every notification this module wrote down and never delivered goes back in
	// the queue now, before the first reading is announced: the queue is running,
	// so it is a message that waits rather than a message that is kept. One older
	// than the resume window is a print nobody is still wondering about.
	if next.notifier != nil {
		next.notifier.Resume()
	}

	if next.profiles != nil && next.auth != nil {
		next.wg.Add(1)

		go func() {
			defer next.wg.Done()

			next.fillProfiles(ctx)
		}()
	}

	if next.feed != nil && next.store != nil {
		next.wg.Add(1)

		go func() {
			defer next.wg.Done()

			keepHeard(ctx, next.feed, next.store, logf)
		}()
	}

	if next.repaint != nil {
		// Two goroutines, one job: the scan is what notices a reading moving, and
		// the painter is what puts it on a message somebody is looking at. Neither
		// one is the poll and neither one is the event stream.
		next.wg.Add(1)

		go func() {
			defer next.wg.Done()

			next.repaint.Follow(ctx)
		}()

		next.wg.Add(1)

		go func() {
			defer next.wg.Done()

			next.repaint.Run(ctx)
		}()
	}

	return next, nil
}

// stop ends one start and waits a short while for its goroutines.
func (a *app) stop() {
	if a == nil || a.cancel == nil {
		return
	}

	a.cancel()

	ended := make(chan struct{})

	go func() {
		a.wg.Wait()
		close(ended)
	}()

	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		// A goroutine still working after two seconds is one holding a socket the
		// host is about to close. Waiting for ever here would be a stop that never
		// answers.
	}

	close(a.done)
}

// problems logs what the feed refused to believe, once per new reason.
func (a *app) problems(ctx context.Context) {
	last := ""

	for {
		select {
		case <-ctx.Done():
			return
		case err := <-a.feed.Problems():
			if err == nil || err.Error() == last {
				continue
			}

			last = err.Error()

			logf("%v", err)
		}
	}
}

// markChanged is the durable event lane reaching the board: every frame about a
// printer marks that printer's screens dirty, after the frame has been announced.
//
// It is a wrapper rather than a second sink because internal/events has exactly
// one, and because marking is free — a lock, a counter and a wake — so it happens
// on the event stream's goroutine without stalling it.
func (a *app) markChanged(inner events.Sink) events.Sink {
	if a.repaint == nil {
		return inner
	}

	return func(event events.Event) {
		if inner != nil {
			inner(event)
		}

		a.repaint.Mark(event.DeviceID)
	}
}

// profileFillTimeout bounds the whole startup pass over the allowlist, so a slow
// Telegram does not hold a shutdown open.
const profileFillTimeout = 30 * time.Second

// fillProfiles asks Telegram who the people on the allowlist are, once, at start.
//
// It is one getChat per person and it runs on its own goroutine rather than on the
// poll: a bot may only ask about somebody who has talked to it, so a refusal is an
// expected answer. internal/bot/profile.go logs one line per person and retries
// nothing, and a screen shows the numeric id until somebody learns better.
// A chat becomes one this bot speaks in because an admin said so, and for no other
// reason. There is deliberately nothing here that infers it from a saved screen: a
// release that did infer it — reading the views a member's private chat leaves behind
// when they press /fleet — was refused, and rightly, because a restart then made that
// member's chat an audience for every notification in the farm.

func (a *app) fillProfiles(ctx context.Context) {
	held, cancel := context.WithTimeout(ctx, profileFillTimeout)
	defer cancel()

	a.profiles.Fill(held, a.auth.People())
}

// quietWindow is how often one printer's absence may be told to the chats. Eight hours is
// long enough that a machine flapping at its network is mentioned at most three times a
// day, and short enough that a machine still away tomorrow morning is mentioned again.
const quietWindow = 8 * time.Hour

// quietDue reports whether this module may tell the chats that a printer has stopped
// reporting. A module with no store remembers for this process only; one with a store
// reads the ledger, so a restart does not reset the window and re-announce an absence that
// has already been mentioned.
func (a *app) quietDue(deviceID string, at time.Time) bool {
	if a.store != nil {
		return a.store.Doc().QuietDue(deviceID, at, quietWindow)
	}

	a.quietMu.Lock()
	defer a.quietMu.Unlock()

	told, known := a.quiet[deviceID]

	return !known || at.Sub(told) >= quietWindow
}

// backDue reports whether a printer answering again may be told to the chats: once per
// printer per quietWindow, whether or not its departure was mentioned.
func (a *app) backDue(deviceID string, at time.Time) bool {
	if a.store != nil {
		return a.store.Doc().BackDue(deviceID, at, quietWindow)
	}

	a.quietMu.Lock()
	defer a.quietMu.Unlock()

	told, known := a.back[deviceID]

	return !known || at.Sub(told) >= quietWindow
}

// toldBack records that the return was mentioned.
func (a *app) toldBack(deviceID string, at time.Time) {
	if a.store != nil {
		if err := a.store.Update(func(doc *store.Document) error {
			doc.MarkToldBack(deviceID, at)

			return nil
		}); err != nil {
			logf("that printer %s was reporting again could not be written down: %v", deviceID, err)
		}

		return
	}

	a.quietMu.Lock()
	a.back[deviceID] = at
	a.quietMu.Unlock()
}

// toldQuiet records that the chats were told. It is written after the line is queued, so a
// process that dies between the two mentions an absence twice rather than never — the
// cheaper of the two failures.
func (a *app) toldQuiet(deviceID string, at time.Time) {
	if a.store != nil {
		if err := a.store.Update(func(doc *store.Document) error {
			doc.MarkToldQuiet(deviceID, at)

			return nil
		}); err != nil {
			logf("that printer %s had stopped reporting could not be written down: %v", deviceID, err)
		}

		return
	}

	a.quietMu.Lock()
	a.quiet[deviceID] = at
	a.quietMu.Unlock()
}

// logContact writes one line when a printer goes quiet or answers again. It is a
// log line and not a message: a printer switched off overnight is not an alert.
func (a *app) logContact(held []fleet.Event) {
	for _, event := range held {
		name := event.Name
		if name == "" {
			name = event.DeviceID
		}

		switch event.Kind {
		case fleet.Lost:
			logf("%s is not reporting (%s); last said %s", name, event.Reading.Age.Round(time.Second),
				wordOr(event, "nothing this build reads"))

			// The card says "not reporting" from the same reading, and the line above
			// it says when the machine went quiet. Once an absence, not once a wobble:
			// a printer that drops off and comes back is one machine with one problem,
			// and a line every time teaches a person to ignore the bot.
			at := time.Now().UTC()

			if a.notifier != nil && a.quietDue(event.DeviceID, at) {
				a.notifier.WentQuiet(event.DeviceID, name, event.Reading.Age)
				a.toldQuiet(event.DeviceID, at)
			}
		case fleet.Regained:
			logf("%s is reporting again", name)

			// The other half of a line already sent. A printer that comes back after its
			// absence was mentioned gets the end of that sentence; one whose absence was
			// silent stays silent, because a "back" nobody was told about is noise.
			at := time.Now().UTC()

			if a.notifier != nil && a.backDue(event.DeviceID, at) {
				a.notifier.ReportingAgain(event.DeviceID, name)
				a.toldBack(event.DeviceID, at)
			}
		}
	}
}

// wordOr is a printer's state word, or a phrase for one it did not report.
func wordOr(event fleet.Event, fallback string) string {
	if word := event.Reading.Word(); word.Known && word.Value != "" {
		return word.Value
	}

	return fallback
}

// printerName answers what this module calls a printer.
func (a *app) printerName(deviceID string) (string, bool) {
	snapshot, ok := a.feed.Snapshot(deviceID)
	if !ok {
		return "", false
	}

	return snapshot.Name, snapshot.Name != ""
}

// seenAt is the moment the module last knew the fleet was reconciled.
func (a *app) seenAt() time.Time {
	if a.store == nil {
		return time.Time{}
	}

	return a.store.SeenAt()
}

// catchUp is the one line a lost cursor earns.
//
// It is a read of job history between the moment this module last knew the fleet
// and now — not a replay of the frames it missed — because a burst of "finished"
// messages for prints that ended at 02:10 is worse than silence: it is
// indistinguishable from news.
func (a *app) catchUp(ctx context.Context, from, to time.Time) {
	if a.notifier == nil {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, fleetReadTimeout)
	defer cancel()

	jobs, err := a.hands.HistoryBetween(ctx, from, to, catchUpLimit)
	if err != nil {
		logf("the catch-up read of job history did not work: %v", err)

		return
	}

	a.notifier.CatchUp(from, to, jobs)

	if a.store != nil {
		if err := a.store.SetSeen(to); err != nil {
			logf("the reconciled moment could not be saved: %v", err)
		}
	}
}

// catchUpLimit bounds the one catch-up read. A hundred prints is more than an
// outage of a day produces on a farm this size, and the line counts them rather
// than listing them.
const catchUpLimit = 100

// volume is one chat's alert volume, read from the store at the moment of sending.
func (a *app) volume(chatID int64) string {
	if a.store == nil {
		return notify.VolumeAll
	}

	return a.store.Doc().Volume(chatID)
}

// muted reports whether a chat has muted one printer.
func (a *app) muted(chatID int64, deviceID string) bool {
	if a.store == nil {
		return false
	}

	return a.store.Doc().Muted(chatID, deviceID)
}

// runningApp is the start in force, or nil before the host has configured this
// module.
func runningApp() *app { return running.Load() }

// lineNotice is internal/notify's ask as the repainter hears it: one printer's message
// in one chat has a line written down for it, so redraw that message and no other.
//
// It is deliberately not a send. Nothing in this module tells Telegram that something
// happened any more: the message is edited, and an edit does not buzz a phone. That is
// the trade the operator made, and it is said out loud in the changelog.
type lineNotice struct{ repaint *bot.Repainter }

// Notice asks for one message to be repainted. A repainter that was never built — the
// bot half is off — answers nothing, which is right: there is no message to draw.
func (n lineNotice) Notice(chatID int64, deviceID string) {
	n.repaint.MarkLine(chatID, deviceID)
}

// storeLines is the store as internal/bot reads the lines above a card through.
type storeLines struct{ store *store.Store }

// Pending answers the rows still worth drawing for one message, oldest first.
func (l storeLines) Pending(chatID int64, deviceID string, at time.Time) []store.Outbox {
	return l.store.Doc().LinesFor(chatID, deviceID, at)
}

// Done removes the rows one paint carried, in one write.
func (l storeLines) Done(ids []string) error { return l.store.DropOutboxRows(ids) }

// everyHeard is how often the module writes down that it has just heard from its
// printers. A card shows an age in minutes, so a minute of drift is invisible, and two
// writes a minute for a one-printer farm costs nothing beside the reads themselves.
const everyHeard = 30 * time.Second

// heardAt is when this module last heard from a printer, as the store remembers it, and
// nil for a module with nowhere to keep one.
func heardAt(st *store.Store) func(string) (time.Time, bool) {
	if st == nil {
		return nil
	}

	return func(deviceID string) (time.Time, bool) {
		doc := st.Doc()

		heard, known := doc.HeardAt(deviceID)

		// A document written before this release recorded no contact at all. The last
		// print it remembers is then the only evidence of when the printer was last heard,
		// and a lower bound — "not since at least 00:34" — is better than dating the printer
		// from the moment this process started.
		if seen, ok := doc.MemoryFor(deviceID); ok && seen.SeenAt.After(heard) {
			return seen.SeenAt, true
		}

		return heard, known
	}
}

// keepHeard writes down that a printer is being heard from.
//
// Nothing else survives a restart with that fact: the reducer dates a printer from the
// first value it applies, so a printer already gone when the process starts is dated from
// the start. That is how a machine that left at 00:36 came to read "last heard 7m ago"
// seventeen hours later, which is exactly the invented freshness this module exists to
// refuse. A printer that is not connected is left alone, so the newest moment it was
// heard stays written down.
func keepHeard(ctx context.Context, feed *printer.Feed, st *store.Store, logf func(string, ...any)) {
	ticker := time.NewTicker(everyHeard)
	defer ticker.Stop()

	for {
		for _, snapshot := range feed.Snapshots() {
			if !snapshot.Connected {
				continue
			}

			at := time.Now().UTC()

			if err := st.Update(func(doc *store.Document) error { return doc.NoteHeard(snapshot.ID, at) }); err != nil {
				logf("when printer %s was last heard could not be written down: %v", snapshot.ID, err)
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// offsetsOf is the store as the long poll writes its place through, and nil for a module the
// operator granted no directory.
//
// Returning the bare field would hand the runner an interface holding a nil pointer, which is not a
// nil interface: NewRunner would take it for a writable place and call it, which is the panic a module
// without a data directory had.
func offsetsOf(st *store.Store) bot.Offsets {
	if st == nil {
		return nil
	}

	return st
}

// outboxOf is the store as internal/notify writes a line through, and nil for a module
// the operator granted no writable directory.
func outboxOf(st *store.Store) notify.Outbox {
	if st == nil {
		return nil
	}

	return storeOutbox{st}
}

// storeOutbox is the store as internal/notify writes an undelivered message
// through, so a notification outlives the process that queued it.
type storeOutbox struct{ store *store.Store }

// Keep writes one notification down, before it is queued.
func (o storeOutbox) Keep(entry notify.Outstanding) (string, error) {
	return o.store.KeepOutbox(store.Outbox{
		ID:        entry.ID,
		ChatID:    entry.ChatID,
		DeviceID:  entry.DeviceID,
		Text:      entry.Text,
		Kind:      entry.Kind,
		JobID:     entry.JobID,
		CreatedAt: entry.CreatedAt,
		Until:     entry.Until,
	})
}

// Done forgets one, after the send returned nil.
func (o storeOutbox) Done(id string) error { return o.store.DropOutbox(id) }

// Waiting is every notification written down and not delivered, oldest first.
func (o storeOutbox) Waiting() []notify.Outstanding {
	held := o.store.Doc().Outbox

	out := make([]notify.Outstanding, 0, len(held))

	for _, entry := range held {
		out = append(out, notify.Outstanding{
			ID:        entry.ID,
			ChatID:    entry.ChatID,
			DeviceID:  entry.DeviceID,
			Text:      entry.Text,
			Kind:      entry.Kind,
			JobID:     entry.JobID,
			CreatedAt: entry.CreatedAt,
			Until:     entry.Until,
		})
	}

	return out
}

// cursorOf is the store as internal/events reads the stream's place through, and
// nil for a module with no directory: such a module starts at the head of the
// stream every time, which is the same rule a first start follows.
func cursorOf(st *store.Store) events.Cursor {
	if st == nil {
		return nil
	}

	return st
}

// logf writes one line to the host's log, which is the only place a person sees
// this process. It carries no timestamp of its own: the host's log does.
func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, name+": "+format+"\n", args...)
}

// answer writes one JSON body, which is every route.
func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if body == nil {
		return
	}

	_ = json.NewEncoder(w).Encode(body)
}

// stdio is the pair the host handed over. Close shuts the reading half, which is
// what ends a session whose host has gone quiet.
type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdio) Close() error                { return os.Stdin.Close() }
