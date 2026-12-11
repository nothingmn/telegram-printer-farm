# Handoff — telegram-printer-farm

Start here if you are new to this repository. This file stands on its own: it assumes no chat history
and no other document. It says where the work lives, how to build and prove it, what the bot does now,
what is deployed and what is not, what is settled, and which facts were measured rather than assumed.

Written 2026-11-27, rewritten 2026-12-11 for the 0.3.x message model. Everything below was read back
from the host at that date: the deployed version, the module's own status route, its store, and the
grants on its printer.

---

## 1. What this is, in one paragraph

A **Prusa Connect service module** that puts a printer farm in a Telegram chat. The module is one Go
process running inside the Connect container as a child of PID 1. It reads the printers it was
granted, follows the platform's durable print events, and drives one Telegram bot whose chat holds
exactly one **console** message — every command is an edit of it — plus one live message per printer,
posted the first time the chat is shown that printer, pinned, and edited for ever after. What happened
to a printer is a line held above the message that shows it, never a message of its own. It answers
the machine's own dialogs, sends pause, resume, stop and reset, and admits people to the chat through
a door the admins control.

## 2. Where the work is

| item | value |
| --- | --- |
| repository | `/home/robchartier/prusa/telegram-printer-farm` on **kevin** (`10.0.0.160`) |
| public remote | `github.com/nothingmn/telegram-printer-farm` (public: the marketplace needs public source) |
| Connect checkout it builds against | `/home/robchartier/prusa/prusa-connect` (`.core` is a relative symlink to it) |
| Connect SDK version in the checkout | `sdk/VERSION`; the release workflow pins `sdk/v0.1.0-beta.1` |
| the instance it runs on | container `prusa_connect`, HTTP on `127.0.0.1:8080`, one printer ("Hermes MK4", MK4, driver `xbuddy`) |
| its store | `/config/config.d/module-data/telegram-printer-farm/telegram-printer-farm.json` inside that container |
| the research it was built from | `/home/robchartier/ProgramManager/docs/program/telegram-farm-bot-capabilities.md` |
| the install and release record | `/home/robchartier/ProgramManager/docs/program/telegram-farm-bot-run.md` |

There is no Go on kevin and none may be installed. Every command below runs in the Go container
against the tree on kevin.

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

To release, run `/home/robchartier/prusa/build-release-tpf.sh`: it builds from `git archive HEAD` and
prints `BUILD-OK <sha>`, and the tree it built is `tpf-build-<first 11 characters of that sha>`. Take
that prefix from the printed line rather than retyping it. Then install, restart, and read the version
back before believing it:

```bash
docker cp /home/robchartier/prusa/tpf-build-<sha11>/release \
  prusa_connect:/config/config.d/tpf-release-<sha11>
docker exec prusa_connect /prusa_connect module add \
  github.com/nothingmn/telegram-printer-farm@<version> \
  -from /config/config.d/tpf-release-<sha11> -approve
docker restart prusa_connect
curl -s http://127.0.0.1:8080/api/v1/modules/com.github.aux.nothingmn.telegram-printer-farm/status
```

Polling reads `false` for 60–120 s after a restart before it flips true; that is normal. A wrong tree
name makes the `docker cp` fail, the `module add` fail, and the restart still "succeed" — the old
version keeps running while everything looks deployed, which is why the version is read back.

## 4. What the bot does now (0.3.x)

- **The console.** One message per chat holds the menu, `/fleet`, `/jobs`, `/alerts`, `/people`,
  `/help`, and every screen a command produces. Nothing posts a screen and then deletes the old one.
  It is not pinned, so the cards keep the top of the chat.
- **A card per printer.** Pressing a printer posts that printer's own message, pinned, and edits it
  from then on: the state word the machine published, what it is doing, the temperatures, the z
  height, and the keys its state accepts at that moment. Asking for a card again posts a fresh one and
  removes the old one, which is the recovery when somebody clears their history — Telegram sends a bot
  no event for that, and an edit to a hidden message still answers success.
- **A plain message gets the fleet.** Somebody on the list who types anything that is not a command
  has the fleet drawn into the console. A word with nothing behind it costs no edit at all; a word
  with a changed farm behind it shows the change. Silence here read as a broken bot.
- **The line.** A print starting, a print ending (finished / failed / cancelled / *I don't know how it
  ended*) and a machine needing a person are a line held above the message for five minutes. Every
  message that shows a printer carries that printer's lines: the card, and the console while it is on
  the fleet or the alerts screen. They are read from the same memory, so the two cannot disagree.
  Telegram does not notify for an edit, so a print does not buzz a phone; that is the operator's
  decision and it is in the changelog.
- **Verbs.** Pause, resume and stop behind buttons that exist only when the printer's state accepts
  them, decided by the guard's table captured from the host. A destructive action is an in-place
  confirmation naming percent done, time left and material, with a nonce that dies in 60 s and is
  bound to the chat and the print; the verb is re-checked against live state before it is sent. Reset
  is offered only for a printer that contradicts itself.
- **Dialogs.** A machine that asks something has its own buttons offered in the chat, behind a
  confirmation that names which button of which dialog is about to be pressed. The dialog id is read
  as the number it is, which is the only form the host accepts.
- **The door.** A stranger's message records a join request and DMs every admin with the person's
  name, `@handle` and numeric id, plus `[Let in]` / `[Deny]`. A request expires after 24 hours, at
  most 20 wait at once, a refusal is remembered for a day, and the last admin cannot be removed. An
  admin who has never DM'd the bot cannot be reached, which the bot says in one line and logs.
- **Alerts and people.** `/alerts` opens with what wants a person now, then this chat's volume and its
  per-printer mutes, and repaints itself when either changes. `/people` names people by Telegram's own
  profile — name, `@handle`, then the role — learned from their next update or one `getChat`.
- **The store.** One JSON document, **schema version 5**, written temp-file-and-rename at 0600,
  refusing a newer schema by name, with an upgrade ladder from v1 that keeps every chat. A chat holds
  several views — one console, one per printer — keyed by chat and device. The v4→v5 step empties the
  outbox, because a 0.2.x row names no printer and has no message to be drawn in.
- **The routes.** `GET /status`, `GET`/`POST /people`, `DELETE /people/{id}`, `GET`/`POST /chats`,
  `DELETE /chats/{id}`, all in `openapi.json` and held to the route table by a test.

## 5. What is deployed, and how that was proved

The live instance runs **0.3.3**, built from commit `e9e13f7` and deployed 2026-12-11. Read back
after the restart: the core logged `telegram-printer-farm 0.3.3 is serving on stdio as pid 15` with
`plugin_version=0.3.3`, readiness `ready=true serving=7 declared=7`, and `/status` answered
`version: 0.3.3`, `polling: true`, `offset_persisted: true`, `commands: 6`, `poll_failing: false`,
queue `Sent 10 · Failed 0 · Refused 0 · Pending 0`. The `linux_amd64` binary is sha256
`d52187703617d70a187e1356931c8932a5bfde1ef1e7069745b68ecbad31fb05`, statically linked.

0.3.3 is the release that answers the marketplace review's one note on 0.3.2: it approved the release
and asked for what a device reports as a dialog — the code, the buttons, the heading, the body — to be
capped and folded to one line. The four fields are now folded and cut where they are read, so every
surface that draws them (the card, the fleet line, the alerts, a Telegram key, a log line) is bounded by
what is stored: 32 characters for the code, 64 for a button label, 100 for the heading, 200 for the body,
the ellipsis counted inside the limit. The dialog id is the one field left exactly as published, because
an answer carries it back to the machine. The same fields arriving on the platform's event frame are
bounded the same way, so a notification and a card cannot disagree about how long a machine may be.
Nothing on the wire changed, so the manifest and `openapi.json` differ from 0.3.2 only in the version.

The store came through untouched: schema 5, and no outbox rows. Nothing was reposted; the startup
baseline repainted the messages it already had. The module logged that it may operate its printer, so
the card offers the verbs.

Before it, 0.3.2 at `c7f024a` was read back the same way: `version: 0.3.2`, serving as pid 40, queue
`Sent 10 · Failed 0 · Refused 0 · Pending 0`, schema 5 with the card at message 4338 and the console at
4346. And 0.3.1 at `2c171d6` before that: `version: 0.3.1`, queue
`Sent 323 · Failed 1 · Refused 0 · Pending 0`, exactly two views, no outbox rows. The module holds the
**`operator`** relation on the printer — checked on the host's grant route rather than inferred:
`{device:07e893bb…, operator, sink:telegram-printer-farm}`.

Every release is proved live after its restart: container healthy, `/status` at the version just
built, chat bound, queue draining, no error lines in the container's log. Gates are re-run by whoever
ships, never taken from a builder's report: `go build`, `go vet`, `go test ./... -count=1`,
`gofmt -l .`, and a race run. A behaviour change is proved to bite by disabling it, watching the named
test fail, restoring, and re-running the whole suite.

## 6. What is not proved, by name

- **No marketplace install of 0.3.x exists.** Published GitHub pre-releases stop at `v0.2.7`
  (2026-12-10). The 0.3.x versions are tagged nowhere and released nowhere; they are commits on
  `origin/main` installed from a local directory. An operator installing from the marketplace gets
  0.2.7, which still sends notifications as separate messages.
- **The 0.3.x model has not been lived through a long print by a person.** The shape is what the
  operator asked for and every message count is held by a test, but the trade it makes — no phone buzz
  for print events — has not been sat with.
- **Snapshots do not exist and are not stubbed.** Deferred by the operator ("skip the camera — we can
  add that later if needed"). There is no provider interface, no button and no storage permission. Do
  not reintroduce a seam for it without a decision.
- **The state-guard table is a capture, not a live read.** A module has no module-facing call for
  `GET /api/v1/vocabularies/device-states`, so `internal/bot/device-states.json` was captured from the
  reference instance and `connectorapi.StateSet.Accepted` decides from it. A printer whose driver is
  not in the capture gets no verb buttons. `scripts/refresh-states.sh` re-captures it.
- **`install.sh` is the generator's script and is stale** — it assumes a Go toolchain on the host. The
  README's container path is the one to follow.

## 7. Decisions that are settled, and must not be reopened casually

1. The bot lives in a chat with several staff; there are exactly two roles, **admin** (admit and
   remove) and **member** (full control of every printer). No finer permissions.
2. Settings are exactly `bot_token`, `admin_user_id`, `farm_name`, `read_every`. Everything else lives
   in the store.
3. Identity is the numeric Telegram user id. Never a username.
4. `/start` is both the door and the menu.
5. A chat holds one console and one live message per printer. Nothing accumulates, and a screen is an
   edit of a message that already exists — except a card somebody asks for again, which is posted
   fresh because that is the only recovery from a cleared chat.
6. A notification is a line inside the message that shows the printer, never a message of its own;
   never progress; a printer that merely went quiet is a line and not an alert. Telegram buzzes for a
   message and not for an edit, so a print does not ring a phone — accepted deliberately, and the
   trade to reopen if the operator ever wants the buzz back.
7. Stop is destructive and lives behind an in-place confirmation with a 60 s nonce bound to the chat
   and the print, and the verb is re-checked against live state before it is sent.
8. A message that is not a command refreshes the fleet in the console. It is an edit of the console,
   so it adds nothing to a chat carrying ordinary conversation.
9. Snapshots are out of this build.
10. **A one-to-one chat is a conversation; a group is a board.** In a one-to-one chat a command's answer is a
    fresh console message (the one it replaces is removed) and every piece of news — started, finished,
    failed, cancelled, needs you, went away, came back — is a message of its own. In a group the console is
    edited in place and news is a line inside the printer's message. The reason is Telegram's: a message is
    announced and an edit is not, so an edit answers only somebody who happens to be looking at that message.
    Three attempts to make an edit count as an answer were reported back from the operator's phone as
    "nothing", which is the whole case for the split. `docs/messages.md` is the authority.
11. What a device reports as a dialog is bounded where it is read: the code, each button label, the
    heading and the body are folded onto one line and cut to 32, 64, 100 and 200 characters, the
    ellipsis counted inside the limit. The dialog id is not touched, because an answer carries it back.
    The same fields on the event frame are bounded to the same ceilings, so a card and a notification
    cannot disagree. Do not move these to the drawing code: a caller that forgets is how a machine's
    paragraph ends up in a message and a log line, which is what the review of 0.3.2 found.

## 8. The facts worth not re-deriving

Measured on the reference instance (read-only) and read out of the platform's own code:

- `com.prusa.connect.device.job.started` and `…job.settled` are **durable state events, once per print,
  with a resumable cursor** (`docs/src/content/docs/event-types.md` in the checkout). `job.settled`
  carries `outcome` ∈ finished/failed/cancelled/unknown, last progress, time printed and filament used.
  `issues.changed` carries the whole issue list and the dialog; `record.changed` carries `connected`
  and `retired`.
- A printer that drops into ATTENTION mid-print makes the host end the job row and start a new one when
  it resumes, so a naive relay is a stream of contradictory start and end lines. Announce no
  unknown-outcome end at all, and announce a start once.
- The dialog lives at `/dialog/code`, `/title`, `/text`, `/buttons`, `/id`. An MK4 sends code and
  buttons and no words, so the code is the only meaning. `core.command.dialog_action` takes `button`
  (string) and `dialog_id` (**integer**): reading `/dialog/id` as text yields nothing, and the host
  refuses the whole command as `ARGUMENT_MALFORMED`, which reaches the person as a button that does
  nothing.
- The state vocabulary for `xbuddy` accepts `pause_print` in `PRINTING` only, `resume_print` in
  `PAUSED` only, and `stop_print` in `PRINTING`, `PAUSED`, `ATTENTION`.
- The issue reason set is closed; `departed` is a printer switched off, `awaiting_operator` is a
  dialog. Only `awaiting_operator` is an alert — a bot that alerts on `departed` pages somebody at
  02:00 every night.
- `deviceapi.Device.Capabilities` is per device and per **epoch**; a cached set can describe a machine
  that is gone, so it is read with the record at the moment a card is drawn or an action taken.
- Telegram: `callback_data` ≤ 64 bytes, ~1 message/second/chat, the `getUpdates` offset must be
  persisted, a bot cannot message somebody who has never messaged it (403). A message is 4096
  characters after entity parsing, so a screen is trimmed rather than refused.
- The host's deadline on a call into a module is 10 s, and its liveness ping every 15 s is answered by
  the connection itself — so no handler may block on a slow read. Every read a screen needs happens on
  the send queue's goroutine, never on the poll's.
- A module may not call the host's web routes, so anything a module needs from them is a capture.

## 9. What is next

1. Publish 0.3.x: the four version strings, the changelog entry, a tag, and a GitHub release created
   fresh as a pre-release — the workflow fires on `published` only, and editing an existing release
   does not trigger it. Published pre-releases currently stop at `v0.2.7`.
2. Watch one long print end to end on the phone: the line appearing above the card, the console
   carrying it too while it is on the fleet, and nothing buzzing.
3. Re-capture `device-states.json` if the printer's firmware moves, and re-run the suite.

## 10. Where to read more

- `README.md` — the operator's side: what it does, how to install it, what it deliberately does not do.
- `docs/messages.md` — the message model: one console, one live message per printer, who paints which
  message, the line above a message, the pin, and what a deleted message costs.
- `docs/marketplace-audit.md` — every review round: finding, fix, holding test.
- `AGENTS.md` — the contract for an agent working here: what the code is for, the platform facts that
  shape it, the decisions already taken, and the mistakes already paid for.
- `internal/bot/guard.go` — why the state table is data and where it came from.
- `internal/events/events.go` — why print transitions are not derived from polling.
- `internal/store/store.go` — the document, its schema version and its upgrade ladder.
