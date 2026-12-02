// The codes this module refuses a caller with.
//
// A refusal a person or a client can see is a registered code, never a bare
// English sentence. The code is what a client switches on to choose a
// translation, and the English sentence travels beside it so a log line and an
// untranslated screen still read.
//
// Registering a code takes its documentation with it: what went wrong, what the
// caller should do, whether sending the same request again can work, and the
// parameters the sentence names. The sdk refuses a registration without them.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// faultDomain is the first half of every code below. It is this module's
// namespace, which the host derived from the Go module path
// github.com/nothingmn/telegram-printer-farm, so no other author can register a
// code under it. The sdk refuses the core namespace, which is what keeps this
// module's codes apart from the server's.
//
// scripts/rename-module.sh rewrites this literal with the module path in go.mod
// and the name in module.yaml, because the four are one identity.
//
//nolint:gochecknoglobals // a domain built once at start-up; a const cannot hold one.
var faultDomain = mustDomain("com.github.aux.nothingmn.telegram-printer-farm")

// The codes this module raises. Add a code here, and nowhere else, so the list
// a client branches on is one file.
//
//nolint:gochecknoglobals // definitions built once at start-up.
var (
	// RouteNotFound is a path this module does not serve.
	RouteNotFound = fault.Register(faultDomain, "ROUTE_NOT_FOUND", http.StatusNotFound, fault.Document(
		"This module does not serve that path",
		"Read openapi.json. Every path in it is relative to the mount the operator gave this module.",
		fault.RetryNever,
		fault.ShowDetail,
		"path",
	))

	// NoPrincipal is a route reached without the host naming who is calling.
	// Every route here answers a person, and an answer built for nobody is one
	// that might name a printer that person may not see, so it is refused.
	NoPrincipal = fault.Register(faultDomain, "NO_PRINCIPAL", http.StatusUnauthorized, fault.Document(
		"This route answers a signed-in person and the request named none",
		"Call it through the Prusa Connect server, which resolves the caller before it makes the call.",
		fault.RetryNever,
		fault.ShowDetail,
	))

	// NoStore is a write route on a module the operator granted no data
	// directory.
	NoStore = fault.Register(faultDomain, "NO_STORE", http.StatusServiceUnavailable, fault.Document(
		"This instance has no writable directory, so nothing can be saved",
		"Reinstall the module with its data grant approved: needs.data in module.yaml is what asks for the directory.",
		fault.RetryNever,
		fault.ShowDetail,
	))

	// Denied is a caller the host says may not do this — write this module's record,
	// or read the allowlist and the chats that record holds — or one whose question
	// the host could not answer. Both are refusals: a question with no answer is
	// never a pass.
	Denied = fault.Register(faultDomain, "DENIED", http.StatusForbidden, fault.Document(
		"That person may not use this module that way",
		"Ask an owner or a manager of this server, which is who configure_resource names.",
		fault.RetryNever,
		fault.ShowDetail,
	))

	// TelegramOff is a route that needs the bot on a module whose bot_token is
	// empty, which is a supported state and not a fault of the caller's.
	TelegramOff = fault.Register(faultDomain, "TELEGRAM_OFF", http.StatusServiceUnavailable, fault.Document(
		"The bot is switched off because no bot_token is set",
		"Set bot_token on this instance's settings page, which restarts the module with the bot on.",
		fault.RetryNever,
		fault.ShowDetail,
	))

	// BadRequest is a body this module cannot read.
	BadRequest = fault.Register(faultDomain, "BAD_REQUEST", http.StatusBadRequest, fault.Document(
		"The body is not what this route reads",
		"Read openapi.json for the body of this route.",
		fault.RetryNever,
		fault.ShowDetail,
		"reason",
	))

	// FleetUnavailable is a read the host could not answer, in a route whose
	// answer would otherwise be built from the module's own memory. It is a
	// refusal rather than a widened read: the route filters printers to the
	// caller's own fleet, and a failed question cannot become "show everything".
	FleetUnavailable = fault.Register(faultDomain, "FLEET_UNAVAILABLE", http.StatusServiceUnavailable, fault.Document(
		"The printer list the caller may see could not be read from the server",
		"Send the request again. If it keeps answering this, the Connect server is not answering device.list.",
		fault.RetryAllowed,
		fault.ShowDetail,
	))

	// NotConfigured is a route reached before the host sent this module its
	// settings. It is a moment, not a state: the host configures a module before
	// it serves anything, and a request that beats it is one a retry answers.
	NotConfigured = fault.Register(faultDomain, "NOT_CONFIGURED", http.StatusServiceUnavailable, fault.Document(
		"This module has not been configured yet",
		"Send the request again in a moment. If it keeps answering this, the host is not completing plugin.configure and the module's log says why.",
		fault.RetryAllowed,
		fault.ShowDetail,
	))

	// ChatAlreadyAllowed is an add for a chat the allowlist already holds.
	ChatAlreadyAllowed = fault.Register(faultDomain, "CHAT_ALREADY_ALLOWED", http.StatusConflict, fault.Document(
		"That chat is already allowed to talk to this bot",
		"Nothing to do. GET /chats lists the chats this bot answers.",
		fault.RetryNever,
		fault.ShowDetail,
	))

	// PersonAlreadyAllowed is an add for a person the allowlist already holds.
	PersonAlreadyAllowed = fault.Register(faultDomain, "PERSON_ALREADY_ALLOWED", http.StatusConflict, fault.Document(
		"That person is already allowed to talk to this bot",
		"Nothing to do. GET /people lists who is allowed.",
		fault.RetryNever,
		fault.ShowDetail,
	))

	// PersonUnknown is a removal of a person the allowlist does not hold.
	PersonUnknown = fault.Register(faultDomain, "PERSON_UNKNOWN", http.StatusNotFound, fault.Document(
		"That person is not on the list, so there is nothing to remove",
		"GET /people lists who is allowed.",
		fault.RetryNever,
		fault.ShowDetail,
	))

	// LastAdmin is a removal that would leave the farm with nobody who can
	// admit anybody, which the module refuses rather than locking the door.
	LastAdmin = fault.Register(faultDomain, "LAST_ADMIN", http.StatusConflict, fault.Document(
		"That is the last admin, and the last admin cannot be removed",
		"Add another admin first. A farm with no admin can never let anybody in again, through the bot or through a chat.",
		fault.RetryNever,
		fault.ShowDetail,
	))

	// ChatUnknown is a removal of a chat the allowlist does not hold.
	ChatUnknown = fault.Register(faultDomain, "CHAT_UNKNOWN", http.StatusNotFound, fault.Document(
		"That chat is not allowed, so there is nothing to remove",
		"GET /chats lists the chats this bot answers.",
		fault.RetryNever,
		fault.ShowDetail,
	))

	// StoreFailed is a change this module accepted and then could not save: a full
	// disk, a directory taken away. The running document is unchanged, which is
	// what makes the refusal true.
	StoreFailed = fault.Register(faultDomain, "STORE_FAILED", http.StatusInternalServerError, fault.Document(
		"The module's own store could not be written, so nothing was changed",
		"Check that the module's data directory is writable and has room, then send the request again.",
		fault.RetryAllowed,
		fault.ShowDetail,
	))
)

// mustDomain builds this module's fault domain. A name the sdk refuses is a
// mistake in this file, so it stops the process at start-up rather than
// answering a caller with an empty code.
func mustDomain(name string) fault.Domain {
	domain, err := fault.NewDomain(name)
	if err != nil {
		panic(fmt.Sprintf("telegram-printer-farm: %s is not a fault domain: %v", name, err))
	}

	return domain
}

// refuse writes one refusal as RFC 9457 frames it, which is the shape the
// generated client reads: the code, the English sentence, the values that
// sentence names, and where the code is documented.
func refuse(w http.ResponseWriter, r *http.Request, raised *fault.Fault) {
	problem := raised.ProblemJSON(r.URL.Path)

	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(problem.Status)

	_ = json.NewEncoder(w).Encode(problem)
}
