# Handoff — telegram-printer-farm

Start here if you are new to this repository. This file stands on its own: it assumes no chat history and
no other document. It says where the work lives, how to build and prove it, what is settled, what is not,
and which facts were measured rather than assumed.

Written 2026-11-27.

---

## 1. What this is, in one paragraph

A **Prusa Connect service module** that puts a printer farm in a Telegram group. The module is one Go
process running inside the Connect container as a child of PID 1. It reads the printers the module was
granted, follows the platform's durable print events, and drives one Telegram bot: a console the whole
chat shares, a live message per printer with pause/resume/stop, and a line above a printer's message
when a print starts, ends or needs a person. It is not published to the marketplace and is not
installed on any instance.

## 2. Where the work is

| item | value |
| --- | --- |
| repository | `/home/robchartier/prusa/telegram-printer-farm` on **kevin** (`10.0.0.160`) |
| Connect checkout it builds against | `/home/robchartier/prusa/prusa-connect` (`.core` is a relative symlink to it) |
| Connect SDK version in the checkout | `sdk/VERSION` = `0.1.0`; the release workflow pins `sdk/v0.1.0-beta.1` |
| the instance that was measured | container `prusa_connect`, HTTP on `127.0.0.1:8080`, one printer ("Hermes MK4", MK4, fw 8.0.2+17092, driver `xbuddy`) |
| the research this was built from | `/home/robchartier/ProgramManager/docs/program/telegram-farm-bot-capabilities.md` |

There is no Go on kevin and none may be installed. Every command below runs in the Go container against
the tree on kevin.

## 3. Build and prove

```bash
build() {
  docker run --rm --user $(id -u):$(id -g) \
    -e HOME=/tmp -e GOCACHE=/tmp/gocache -e GOPATH=/tmp/gopath -e CGO_ENABLED=0 \
    -v /home/robchartier/prusa:/work -w /work/telegram-printer-farm \
    golang:1.26.11 "$@"
}

build go build ./...
build go vet ./...
build go test ./... -count=1
build gofmt -l .
```

Read `gofmt -l .`'s **output**, not its exit status: it exits 0 while listing unformatted files.

The race detector is a separate run because it needs cgo:

```bash
docker run --rm --user $(id -u):$(id -g) -e HOME=/tmp -e GOCACHE=/tmp/gocache -e GOPATH=/tmp/gopath \
  -e CGO_ENABLED=1 -v /home/robchartier/prusa:/work -w /work/telegram-printer-farm \
  golang:1.26.11 go test ./... -race -count=1
```

## 4. What is built

- **The door.** A stranger's message or `/start` records a join request and DMs every admin with the
  person's name, @username and numeric id, plus `[Let in]` / `[Deny]`. A request expires after 24 hours,
  at most 20 wait at once, and a refusal is remembered for a day. Approving writes the person onto the
  allowlist with the admin's id and the moment; the new member gets a welcome. An admin who has never
  DM'd the bot cannot be reached, which the bot says in one line in the chat and logs.
- **The menu.** `/start` is both doors: an allowed person gets `[Fleet] [Jobs] [Alerts] [People] [Help]`
  as buttons; a stranger gets the join request.
- **The fleet and the card.** `/fleet` lists every printer with state, percent, time left, or
  `not reporting` and how long. Each printer's name is a button that opens its card in a message of
  its own — posted once, pinned, and edited from then on — showing file, material, percent, remaining
  time, temperatures and z, and offering the controls the guard accepts: `Pause` while printing,
  `Resume` while paused, `Stop`, `⟳ Refresh`. A command is answered by editing the chat's one
  console message; a printer's screen by editing that printer's message (see `docs/messages.md`).
- **Stop.** A confirmation in place naming percent done, time left and the material, with a nonce that
  dies in 60 s and is bound to the chat and the print. Every refusal path is logged with which check
  failed.
- **Alerts and people.** `/alerts` opens with what wants a person now — printers with a dialog up,
  then printers nothing is being heard from — and puts this chat's volume and its per-printer mutes
  underneath; it repaints itself when either changes. `/people` names people by Telegram's own
  profile (name, `@handle`, then the role on the end), learned from their next update or one
  `getChat`, so no row prints "the first admin" or a bare role word.
- **Notifications.** A print starting, a print ending (finished / failed / cancelled / *I don't know how
  it ended*) and a printer that needs a person (`awaiting_operator`, repeated at most every 10
  minutes) are a line held above that printer's card for five minutes, never a message of their own.
  Telegram does not notify for an edit, so a print does not buzz a phone; that is the operator's
  decision and it is stated in the changelog. Per-chat volume is everything / errors only / off;
  per-printer mute.
- **The store.** One JSON document, schema version 5, written temp-file-and-rename at 0600, refusing a
  newer schema by name, with an upgrade ladder from v1 that keeps every chat, and a v4→v5 step that
  empties the outbox because a 0.2.x row names no printer. A chat holds several views — one console,
  one per printer — keyed by chat and device. Every mutating route re-asks the host who is calling and
  follows through to the file write.
- **The routes.** `GET /status`, `GET`/`POST /people`, `DELETE /people/{id}`, `GET`/`POST /chats`,
  `DELETE /chats/{id}`, all documented in `openapi.json` and held to the route table by a test.

## 5. What is not proved, by name

- **Nothing has run against a live host.** No module was installed, no Connect server was talked to by
  this code, and no Telegram bot was created. Every test is a fake or an `httptest` server. The
  subscription, the long poll, the command path and the store have never met a real instance.
- **No bot token exists for this module**, so the Telegram half has never been exercised end to end.
  `README.md` §"Installing it" is the ordered procedure, written but not walked.
- **Snapshots do not exist and are not stubbed.** Deferred by the operator ("skip the camera — we can add
  that later if needed"). There is no provider interface, no button and no storage permission. Do not
  reintroduce a seam for it without a decision.
- **The state-guard table is a capture, not a live read.** A module has no module-facing call for
  `GET /api/v1/vocabularies/device-states`, so `internal/bot/device-states.json` was captured from the
  reference instance on 2026-11-27 and `connectorapi.StateSet.Accepted` decides from it. A printer whose
  driver is not in the capture gets no verb buttons. `scripts/refresh-states.sh` re-captures it.
- **Dialog answering is not built.** `attention` notifies; the card does not offer the dialog's buttons.
- **The marketplace release has not been run.** `.github/workflows/release.yml` is copied from
  `wled-printer-status`'s shape and pins the same `core-ref`; no release, tag or submission exists.
- **`install.sh` is the generator's script and is stale** — it assumes a Go toolchain on the host. The
  README's container path is the one to follow.

## 6. Decisions that are settled, and must not be reopened casually

1. The bot lives in a group with several staff; there are exactly two roles, **admin** (admit and remove)
   and **member** (full control of every printer). No finer permissions.
2. Settings are exactly `bot_token`, `admin_user_id`, `farm_name`, `read_every`. Everything else lives in
   the store.
3. Identity is the numeric Telegram user id. Never a username.
4. `/start` is both the door and the menu.
5. A notification is a line held inside the printer's message, never a message of its own; never
   progress; a printer that merely went quiet is a line and not an alert. Telegram buzzes for a message
   and not for an edit, so a print does not ring a phone — accepted deliberately, and the trade to
   reopen if the operator ever wants the buzz back.
6. Stop is destructive and lives behind an in-place confirmation with a 60 s nonce bound to the chat and
   the print, and the verb is re-checked against live state before it is sent.
7. Snapshots are out of this build.

## 7. The facts worth not re-deriving

Measured on the reference instance on 2026-11-27 (read-only):

- `com.prusa.connect.device.job.started` and `…job.settled` are **durable state events, once per print,
  with a resumable cursor** (`docs/src/content/docs/event-types.md` in the checkout). `job.settled`
  carries `outcome` ∈ finished/failed/cancelled/unknown, last progress, time printed, filament used.
- The device-state vocabulary for `xbuddy` accepts `pause_print` in `PRINTING` only, `resume_print` in
  `PAUSED` only, and `stop_print` in `PRINTING`, `PAUSED`, `ATTENTION`.
- The issue reason set is closed; `departed` is a printer switched off, `awaiting_operator` is a dialog.
- `deviceapi.Device.Capabilities` is per device and per **epoch**; a cached set can describe a machine
  that is gone.
- Telegram: `callback_data` ≤ 64 bytes, ~1 message/second/chat, `getUpdates` offset must be persisted,
  a bot cannot message somebody who has never messaged it (403).
- The host's deadline on a call into a module is 10 s, and the liveness ping every 15 s is answered by
  the connection itself — so no handler may block on a slow read. Every read a screen needs happens on
  the send queue's goroutine, never on the poll's.

## 8. What is next, in the operator's order

1. Install it on the instance and walk `README.md` §"Installing it" end to end: create the bot, add it to
   the group, `/start` as the admin, admit one member.
2. Answer a real dialog from the chat (`dialog_action`), which is the one action the research ranks
   fourth and the code does not have.
3. Publish: signing key, trusted publisher, a `v0.2.0` release whose tag ends with the manifest's
   version, pre-release ticked for a beta.

## 9. Where to read more

- `README.md` — the operator's side: what it does, how to install it, what it deliberately does not do.
- `docs/messages.md` — the message model: one console plus one live message per printer, who paints
  which message, the line above a card, the pin, and what a deleted message costs.
- `AGENTS.md` — the contract for an agent working here: what the code is for, the platform facts that
  shape it, the decisions already taken, and the mistakes already paid for.
- `internal/bot/guard.go` — why the state table is data and where it came from.
- `internal/events/events.go` — why print transitions are not derived from polling.
- `internal/store/store.go` — the document, its schema version and its upgrade ladder.
