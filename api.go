package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/fault"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// The two things an access question names.
//
// The action is spelled exactly as the host's authorization vocabulary spells it,
// and the object is the resource *kind*: a module's question about its own instance
// is asked about the kind it is declared under, because a per-instance question is
// not one the API has.
const (
	actionConfigureResource = "configure_resource"

	objectTypeResourceKind = "resource_kind"
	objectKind             = "sink"
)

// accessKept is how long the host's answer is kept, per person. Thirty seconds is
// long enough that a page's handful of writes is one question, short enough that a
// role changed on the host takes effect while a person is still looking at the page.
// A failed question is never kept.
const accessKept = 30 * time.Second

// fleetReadTimeout bounds the printer-list read a route makes. The host's own
// deadline on a call into this module is 10 s, and this route also has to have room
// to write its answer.
const fleetReadTimeout = 5 * time.Second

// route is one path this module serves.
//
// It is a table rather than a run of mux.HandleFunc calls because two things are
// checked against it: openapi.json must declare every path, and every route with
// mutates set must reach a file write. Both checks are tests, so a route added
// without them fails the gate rather than the review.
type route struct {
	method  string
	pattern string
	handler http.HandlerFunc
	// mutates reports that this route changes the module's own store. A route
	// with mutates set is written through update, which asks the host who is
	// calling and writes the document before it answers.
	mutates bool
}

// table is every route, in the order a reader of openapi.json sees them.
func table() []route {
	return []route{
		{http.MethodGet, "/status", statusRoute, false},
		{http.MethodGet, "/people", peopleRoute, false},
		{http.MethodPost, "/people", addPersonRoute, true},
		{http.MethodDelete, "/people/{id}", removePersonRoute, true},
		{http.MethodGet, "/chats", chatsRoute, false},
		{http.MethodPost, "/chats", addChatRoute, true},
		{http.MethodDelete, "/chats/{id}", removeChatRoute, true},
	}
}

// routes is the surface this module serves, written as any Go program writes one.
// The paths carry no prefix: /status here is
// /api/v1/modules/com.github.aux.nothingmn.telegram-printer-farm/status to a caller.
func routes() http.Handler {
	mux := http.NewServeMux()

	for _, held := range table() {
		mux.HandleFunc(held.method+" "+held.pattern, held.handler)
	}

	// Everything else is this module's own refusal. It carries the code from
	// faults.go and names the path, which is what proves the group prefix was taken
	// off before the request arrived.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		refuse(w, r, RouteNotFound.
			New("this module serves no route at "+r.URL.Path).
			With(fault.StringParam("path", r.URL.Path)))
	})

	return mux
}

// statusRoute answers the farm as this module holds it, and what the bot is doing.
//
// # Whose printers
//
// The readings this module holds are the whole fleet it may observe, because that
// is what its own grant is. The person asking is not the module. So the answer is
// filtered to the printers *they* may see, asked of the host once per request with
// their principal — and a host that cannot answer is a refusal, never a widened
// read. A person who may see nothing gets an empty list, which is an answer.
func statusRoute(w http.ResponseWriter, r *http.Request) {
	principal := routesapi.PrincipalOf(r)
	if !permitted(w, r, "read this module's people, chats and counters") {
		return
	}

	current := runningApp()
	if current == nil {
		refuse(w, r, NotConfigured.New("the host has not sent this module its settings yet"))

		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), fleetReadTimeout)
	defer cancel()

	visible, err := visibleIDs(ctx, principal)
	if err != nil {
		refuse(w, r, FleetUnavailable.New("the printer list could not be read for this caller: "+err.Error()))

		return
	}

	snapshots := current.feed.Snapshots()
	shown := make([]printerStatus, 0, len(snapshots))

	for _, snapshot := range snapshots {
		if !visible[snapshot.ID] {
			continue
		}

		shown = append(shown, describePrinter(snapshot))
	}

	answer(w, http.StatusOK, map[string]any{
		"module":         name,
		"version":        string(release),
		"farm_name":      current.settings.FarmName,
		"principal":      principal,
		"started_at":     current.startedAt.UTC(),
		"uptime_seconds": int(time.Since(current.startedAt).Seconds()),
		"printers":       shown,
		"printer_count":  len(shown),
		"watch":          current.watchStatus(len(shown), len(snapshots)),
		"telegram":       current.telegramStatus(),
		"store":          current.storeStatus(),
		"people":         current.peopleList(),
		"chats":          current.chatList(),
		"alerts":         current.alerts(),
		"notifications":  current.notificationCounts(),
	})
}

// peopleRoute lists who may talk to the bot.
func peopleRoute(w http.ResponseWriter, r *http.Request) {
	if !permitted(w, r, "read who may use this bot") {
		return
	}

	current := runningApp()
	if current == nil {
		refuse(w, r, NotConfigured.New("the host has not sent this module its settings yet"))

		return
	}

	answer(w, http.StatusOK, map[string]any{
		"people":  current.peopleList(),
		"pending": current.pendingList(),
		"stored":  current.store != nil,
	})
}

// addPersonRoute writes one person onto the allowlist.
func addPersonRoute(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		Role string `json:"role"`
	}

	if err := decode(w, r, &body); err != nil {
		refuse(w, r, BadRequest.New(err.Error()))

		return
	}

	if body.ID == 0 {
		refuse(w, r, BadRequest.New("this route needs a numeric Telegram user id in the body's id member"))

		return
	}

	role := body.Role
	if role == "" {
		role = store.RoleMember
	}

	if role != store.RoleAdmin && role != store.RoleMember {
		refuse(w, r, BadRequest.New(fmt.Sprintf("%q is not a role; it is %q or %q", role, store.RoleAdmin, store.RoleMember)))

		return
	}

	update(w, r, http.StatusCreated, func(doc *store.Document) (any, error) {
		person := store.Person{ID: body.ID, Name: body.Name, Role: role, AddedAt: time.Now().UTC()}
		if err := doc.AddPerson(person); err != nil {
			return nil, err
		}

		return map[string]any{"id": person.ID, "role": person.Role, "added_at": person.AddedAt}, nil
	})
}

// removePersonRoute takes one person off the allowlist.
func removePersonRoute(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		refuse(w, r, BadRequest.New("this route needs a numeric user id in the path, such as /people/123456789"))

		return
	}

	update(w, r, http.StatusOK, func(doc *store.Document) (any, error) {
		// The route's caller is the host's principal, not a numeric Telegram id,
		// so the removal is recorded with the moment and without an actor. Who a
		// principal is, is the server's record and not this module's.
		if err := doc.RemovePerson(id, 0, time.Now()); err != nil {
			return nil, err
		}

		return map[string]any{"removed": id}, nil
	})
}

// chatsRoute lists the chats the bot speaks in.
func chatsRoute(w http.ResponseWriter, r *http.Request) {
	if !permitted(w, r, "read where this bot speaks") {
		return
	}

	current := runningApp()
	if current == nil {
		refuse(w, r, NotConfigured.New("the host has not sent this module its settings yet"))

		return
	}

	answer(w, http.StatusOK, map[string]any{
		"chats":  current.chatList(),
		"stored": current.store != nil,
	})
}

// addChatRoute records one chat the bot speaks in.
//
// It is the path for an operator who would rather paste a chat id than say /start
// in the group, and it ends in the same document an admin's /start writes.
func addChatRoute(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}

	if err := decode(w, r, &body); err != nil {
		refuse(w, r, BadRequest.New(err.Error()))

		return
	}

	if body.ID == 0 {
		refuse(w, r, BadRequest.New("this route needs a chat id in the body's id member"))

		return
	}

	now := time.Now()

	update(w, r, http.StatusCreated, func(doc *store.Document) (any, error) {
		chat := store.Chat{ID: body.ID, Title: body.Title, AddedAt: now.UTC()}
		if err := doc.AddChat(chat); err != nil {
			return nil, err
		}

		return map[string]any{"id": chat.ID, "title": chat.Title, "added_at": chat.AddedAt}, nil
	})
}

// removeChatRoute stops the bot speaking in one chat, and forgets everything kept
// for it.
func removeChatRoute(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		refuse(w, r, BadRequest.New("this route needs a chat id in the path, such as /chats/-1001234567890"))

		return
	}

	update(w, r, http.StatusOK, func(doc *store.Document) (any, error) {
		if err := doc.RemoveChat(id); err != nil {
			return nil, err
		}

		return map[string]any{"removed": id}, nil
	})
}

// change is one edit of the document, with what to answer when it works.
type change func(doc *store.Document) (any, error)

// update is every mutating route: one question to the host, one write to the store,
// one answer.
//
// The order is the one that costs nothing to get right and everything to get wrong:
// ask who is calling, refuse if the answer is no or if there is no answer, then
// write. A route that applied its change in memory and answered 2xx would look
// right until the next restart silently undid it.
func update(w http.ResponseWriter, r *http.Request, status int, do change) {
	current := runningApp()
	if current == nil {
		refuse(w, r, NotConfigured.New("the host has not sent this module its settings yet"))

		return
	}

	if current.store == nil {
		refuse(w, r, NoStore.New("this instance was granted no data directory, so nothing can be kept"))

		return
	}

	if !authorized(w, r) {
		return
	}

	var out any

	err := current.store.Update(func(doc *store.Document) error {
		var inner error

		out, inner = do(doc)

		return inner
	})
	if err != nil {
		refuseStore(w, r, err)

		return
	}

	answer(w, status, out)
}

// refuseStore answers a change the store would not make.
func refuseStore(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrDuplicateChat):
		refuse(w, r, ChatAlreadyAllowed.New("that chat is already one this bot speaks in"))
	case errors.Is(err, store.ErrNoSuchChat):
		refuse(w, r, ChatUnknown.New("that chat is not one this bot speaks in"))
	case errors.Is(err, store.ErrDuplicatePerson):
		refuse(w, r, PersonAlreadyAllowed.New("that person is already allowed"))
	case errors.Is(err, store.ErrNoSuchPerson):
		refuse(w, r, PersonUnknown.New("that person is not on the list"))
	case errors.Is(err, store.ErrLastAdmin):
		refuse(w, r, LastAdmin.New("that is the last admin, and a farm with no admin can never admit anybody again"))
	default:
		refuse(w, r, StoreFailed.New("the module's store could not be written: "+err.Error()))
	}
}

// question is one access question, keyed by the person it is about. One action is
// asked here, so it is not part of the key.
type question struct{ person string }

// keptAnswer is one answer and the moment it stops being one.
type keptAnswer struct {
	allowed bool
	until   time.Time
}

// answers is the host's answers, kept for accessKept.
//
//nolint:gochecknoglobals // a cache of one question, read and written under its lock.
var (
	answersMu sync.Mutex
	answers   = map[question]keptAnswer{}
)

// authorized asks the host whether the person calling may change this module, and
// answers false when it may not — writing the refusal itself.
//
// A question that cannot be answered is a refusal and never a pass: the host not
// answering is not permission, and a route that treated it as one would be a route
// that a slow moment turns into an open door.
func authorized(w http.ResponseWriter, r *http.Request) bool {
	return mayConfigure(w, r, routesapi.PrincipalOf(r), "change this module", "so nothing was written")
}

// permitted asks whether the caller may read this module's own records: who may use
// the bot, which chats it speaks in, and the allowlist that /status carries.
//
// These were reads that any signed-in viewer could make, and a review refused that.
// An allowlist of Telegram ids, names and usernames is not printer telemetry: it says
// who has been let into a farm and who is waiting at the door, and configuring the
// module is the permission that already covers changing it. So reading it takes the
// same question, asked for the same person.
func permitted(w http.ResponseWriter, r *http.Request, what string) bool {
	return mayConfigure(w, r, routesapi.PrincipalOf(r), what, "so nothing was read")
}

// mayConfigure is the one access question this module asks about a person.
func mayConfigure(w http.ResponseWriter, r *http.Request, person, what, refusal string) bool {
	if person == "" {
		refuse(w, r, NoPrincipal.New("this route asks to "+what+" and the request named no caller"))

		return false
	}

	allowed, err := mayAsk(r.Context(), person)
	if err != nil {
		refuse(w, r, Denied.New("the host could not say whether that person may "+what+": "+err.Error()))

		return false
	}

	if !allowed {
		refuse(w, r, Denied.New("the host answered that this person may not "+what+", "+refusal))

		return false
	}

	return true
}

// mayAsk answers whether one person may configure this module, from the host's own
// answer or from one kept from a question asked within accessKept.
func mayAsk(ctx context.Context, person string) (bool, error) {
	asked := question{person: person}
	now := time.Now()

	answersMu.Lock()
	kept, ok := answers[asked]
	answersMu.Unlock()

	if ok && now.Before(kept.until) {
		return kept.allowed, nil
	}

	if accessClient == nil {
		return false, errors.New("this module has no session with the host to ask")
	}

	ctx, cancel := context.WithTimeout(ctx, fleetReadTimeout)
	defer cancel()

	decision, err := accessClient.Check(ctx, accessapi.CheckParams{
		// The person, never empty: an empty subject is the module asking about
		// itself, and the module's own grant is not what somebody else's request is
		// decided by.
		Subject:    person,
		Action:     actionConfigureResource,
		ObjectType: objectTypeResourceKind,
		ObjectID:   objectKind,
	})
	if err != nil {
		return false, fmt.Errorf("ask whether %s may configure this module: %w", person, err)
	}

	answersMu.Lock()
	defer answersMu.Unlock()

	for other, answer := range answers {
		if !now.Before(answer.until) {
			delete(answers, other)
		}
	}

	answers[asked] = keptAnswer{allowed: decision.Allowed, until: now.Add(accessKept)}

	return decision.Allowed, nil
}

// visibleIDs is the printers one person may see, asked of the host with their own
// principal.
//
// It makes no answer of its own: a failed read is an error the route refuses on,
// because "I could not find out" and "you may see nothing" are different sentences
// and only one of them is true.
func visibleIDs(ctx context.Context, principal string) (map[string]bool, error) {
	if fleetClient == nil {
		return nil, errors.New("this module has no session with the host")
	}

	visible := map[string]bool{}
	offset := 0

	for page := 0; page < 20; page++ {
		answer, err := fleetClient.List(ctx, deviceapi.ListParams{
			Principal: principal,
			Limit:     deviceapi.MaxPageLimit,
			Offset:    offset,
		})
		if err != nil {
			return nil, err
		}

		for _, device := range answer.Items {
			visible[device.ID] = true
		}

		offset += len(answer.Items)

		if len(answer.Items) == 0 || offset >= answer.Total {
			break
		}
	}

	return visible, nil
}

// printerStatus is one printer in the status answer.
//
// The two numbers are pointers on purpose: an absent progress and a progress of
// zero are different readings, and a liveness pair that answered "0%" for a printer
// nobody has heard from is the lie internal/printer exists to prevent.
type printerStatus struct {
	ID         string   `json:"id"`
	Name       string   `json:"name,omitempty"`
	State      string   `json:"state"`
	Connected  bool     `json:"connected"`
	Stale      bool     `json:"stale"`
	AgeSeconds int      `json:"age_seconds"`
	Progress   *float64 `json:"progress,omitempty"`
	RemainingS *int64   `json:"remaining_seconds,omitempty"`
}

// describePrinter renders one snapshot for the status answer.
func describePrinter(snapshot printer.Snapshot) printerStatus {
	held := printerStatus{
		ID:         snapshot.ID,
		Name:       snapshot.Name,
		State:      "unknown",
		Connected:  snapshot.Connected,
		Stale:      snapshot.Stale,
		AgeSeconds: int(snapshot.Age.Seconds()),
	}

	if word := snapshot.Word(); word.Known && word.Value != "" {
		held.State = word.Value
	}

	if progress, ok := snapshot.LiveProgress(); ok {
		held.Progress = &progress
	}

	if left, ok := snapshot.LiveRemaining(); ok {
		seconds := int64(left.Seconds())
		held.RemainingS = &seconds
	}

	return held
}

// watchStatus is the module's own counters, and the rule that keeps them honest.
//
// The counters are the module's, over every printer it is granted — not over the
// caller's list. A caller who may see one printer of four would read totals that
// include the other three, which leaks the fleet by arithmetic even though the
// printer list beside it is filtered. So the counters are answered only when the
// caller's visible set is the whole of what this module reads, and otherwise they
// say why they are withheld rather than being quietly filtered into a number that
// means something else.
func (a *app) watchStatus(shownCount, total int) map[string]any {
	if a.watch == nil || a.events == nil {
		return map[string]any{"available": false}
	}

	if shownCount != total {
		return map[string]any{
			"withheld": "this module reads printers that are not in your list, so its counters would count them",
		}
	}

	return map[string]any{
		"ticks":       a.watch.Ticks(),
		"transitions": a.watch.Counts(),
		"events":      a.events.Counts(),
	}
}

// storeStatus is what the status answer says about the module's own document.
func (a *app) storeStatus() map[string]any {
	if a.store == nil {
		return map[string]any{"writable": false, "schema_version": 0}
	}

	return map[string]any{
		"writable":       true,
		"path":           a.store.Path(),
		"schema_version": a.store.Doc().SchemaVersion,
	}
}

// notificationCounts is what the module has announced, and what it decided not to.
//
// It answers zeros when there is no notifier, which is the configuration every fresh
// install has: a module with no bot_token runs without the Telegram half, and a status
// request has to be answered rather than crash on the component that is not there.
func (a *app) notificationCounts() map[string]any {
	if a.notifier == nil {
		return map[string]any{"sent": 0, "failed": 0, "skipped": 0}
	}

	sent, skipped := a.notifier.Counts()

	// sent is what arrived; failed is what Telegram or the queue refused since this
	// start, and every one of those is still written down, waiting for the next
	// start to replay it.
	return map[string]any{"sent": sent, "failed": a.notifier.Failed(), "skipped": skipped}
}

// telegramStatus is what the status answer says about the conversation.
func (a *app) telegramStatus() map[string]any {
	if a.runner == nil {
		return map[string]any{"configured": false}
	}

	out := map[string]any{"configured": true, "health": a.runner.Health()}

	if a.queue != nil {
		out["queue"] = a.queue.Counts()
	}

	return out
}

// chatList is the chats the bot speaks in, as a person reads them.
func (a *app) chatList() []map[string]any {
	doc := store.Document{}

	if a.store != nil {
		doc = a.store.Doc()
	}

	out := make([]map[string]any, 0, len(doc.Chats))

	for _, chat := range doc.Chats {
		out = append(out, map[string]any{
			"id":       chat.ID,
			"title":    chat.Title,
			"kind":     chat.Kind,
			"added_at": chat.AddedAt.UTC(),
		})
	}

	return out
}

// peopleList is the allowlist, as a person reads it. It answers roles and never a
// secret: a numeric id and the words Telegram gave are what it holds.
func (a *app) peopleList() []map[string]any {
	doc := store.Document{}

	if a.store != nil {
		doc = a.store.Doc()
	}

	people := doc.PeopleList()
	out := make([]map[string]any, 0, len(people))

	for _, person := range people {
		out = append(out, map[string]any{
			"id":       person.ID,
			"name":     person.Name,
			"username": person.Username,
			"role":     person.Role,
			"added_by": person.AddedBy,
			"added_at": person.AddedAt.UTC(),
		})
	}

	return out
}

// pendingList is who is waiting at the door.
func (a *app) pendingList() []map[string]any {
	doc := store.Document{}

	if a.store != nil {
		doc = a.store.Doc()
	}

	waiting := doc.PendingRequests(time.Now())
	out := make([]map[string]any, 0, len(waiting))

	for _, request := range waiting {
		out = append(out, map[string]any{
			"id":           request.ID,
			"name":         request.Name,
			"username":     request.Username,
			"chat_id":      request.ChatID,
			"requested_at": request.RequestedAt.UTC(),
		})
	}

	return out
}

// alerts is each chat's volume, as a person reads it.
func (a *app) alerts() []map[string]any {
	doc := store.Document{}

	if a.store != nil {
		doc = a.store.Doc()
	}

	out := make([]map[string]any, 0, len(doc.Chats))

	for _, chat := range doc.Chats {
		out = append(out, map[string]any{
			"chat_id": chat.ID,
			"volume":  doc.Volume(chat.ID),
		})
	}

	return out
}

// decode reads one JSON body, refusing one this module cannot read and one larger
// than routesapi carries.
func decode(w http.ResponseWriter, r *http.Request, into any) error {
	r.Body = http.MaxBytesReader(w, r.Body, routesapi.MaxModuleBody)

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(into); err != nil {
		return fmt.Errorf("the body could not be read: %w", err)
	}

	return nil
}
