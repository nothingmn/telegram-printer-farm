# The agent contract for telegram-printer-farm

**What this file is.** The standing instructions an agent reads before touching anything here: what the
code is for, which platform facts shape it, which decisions the operator has already made, and which
mistakes have already been paid for. A rule that would be the same in any Go project does not belong
here.

**Its name and where it sits.** It is `AGENTS.md`, at the root of the tree, because that is the file an
agent looks for first and `README.md` and `docs/handoff.md` both point at it. It spent its first day as
`docs/agent-contract.md`: the writing tool refuses to create a file called `AGENTS.md` without the
operator's explicit consent, so it was written under another name until he gave that consent.

It is written for an agent who arrives knowing nothing and has to change one thing without breaking
three.

---

## 1. What this is, and why it exists

`telegram-printer-farm` is a **Prusa Connect service module**: an out-of-process binary the Connect
server starts as a child, speaks `wirerpc` to over stdio, and proxies HTTP into. It has no page in the
app and no database of its own.

It puts a printer farm in a **Telegram chat**. A chat holds one **console** message — the menu, the fleet,
the prints that ended, the alerts, the people — and one **live message per printer**, posted the first time
that chat is shown the printer, pinned, and edited for ever afterwards.

**A one-to-one chat is a conversation; a group is a board.** In a one-to-one chat every command's answer is
a fresh console message (the one it replaces is removed) and what happened to a printer is a message of its
own, because Telegram announces a message and says nothing when a message is edited. In a group the console
is edited in place and what happened to a printer is a line held inside the messages that show it for five
minutes. The model is set out in `docs/messages.md`; it is the authority for anything that draws or
notifies.

Two facts about the audience decide most of the design:

- **The bot lives in a group chat with several staff**, and two roles are the whole of the permission
  model: an **admin** may admit and remove people, a **member** controls every printer. The operator's
  decision of 2026-11-27 is that there are no finer permissions — no per-printer grant, no per-action
  grant — and the code must not invent one.
- **Identity is the numeric Telegram user id.** A username changes and is not unique over time, so
  authorising on one is a door that opens for whoever takes the name that day.

## 2. Where the process runs — the fact that explains most of the code

**The module process runs inside the `prusa_connect` Docker container**, a Debian image, as a child of
that container's PID 1. It does not run on the host.

- Binaries must be static (`CGO_ENABLED=0`). A dynamically linked build can fail to start inside the
  container with no useful error.
- **There is no Go on the host, and none may be installed.** Every build and test runs in a container
  (§4).
- The module has **no public address**: Telegram reaches it only because the module asks, with
  `getUpdates`. A webhook is not available (no public DNS, no certificate) and must not be added.
- The host's log is the only place a person sees this process. Its stderr goes there; nothing on the
  wire carries a log line.

## 3. Layout, file by file

| path | what it is |
| --- | --- |
| `main.go` | **The process.** Handshake, lifecycle set, settings, and the wiring: a `printer.Feed` (telemetry), an `events.Watcher` (durable events), a `fleet.Watcher` (contact), a `bot.Runner` (the long poll), a `telegram.Queue` (sends) and a `notify.Notifier`. Also the adapter `queuePoster` and `cursorOf`. |
| `api.go` | **The routes**: `GET /status`, `GET`/`POST /people`, `DELETE /people/{id}`, `GET`/`POST /chats`, `DELETE /chats/{id}`. One access question per write, one store write, one answer; `mayAsk` keeps the host's answer for 30 s per person. |
| `settings.go` | The four settings and their refusals: `bot_token`, `admin_user_id`, `farm_name`, `read_every`. `admin_user_id` is text on purpose — a numeric option could not be told from a zero default. |
| `faults.go` | The fault domain literal and every refusal code. **The domain is hardcoded** and must match the repository owner (§8). |
| `module.yaml` | The manifest: name, version, platforms, four `options`, `needs.data`, `permissions: observe, operate`, `checks: configure_resource`, one `egress`. Its key set is closed. |
| `openapi.json` | The route fragment, every path relative to the mount. A test holds `table()` and this document to each other. |
| `internal/printer/` | **The reducer and the telemetry feed.** `Apply`, `State.Snapshot`, the path readers and the offline-honesty rule (`StaleAfter`, `LiveProgress`, `Terminal`). Driven by a real printer since 2026-11-18 in `wled-printer-status`; here it is a `Feed` over the whole fleet. |
| `internal/events/` | **The durable lane.** Follows `job.started`, `job.settled`, `issues.changed` and `record.changed` with a resumable cursor, decodes them into words, dedupes against what has already been announced, and answers a lost cursor with one catch-up read. |
| `internal/fleet/` | **Contact, and the hands.** `Derive` answers the one transition no event carries — a printer that stopped answering with a job on the bed — and nothing else. `Hands` is the bot's view of the fleet: `Snapshots`, `Record`, `Jobs`, `History`, `Command`. |
| `internal/notify/` | **What a chat hears.** Volume per chat, mute per printer, the news kinds, the repeat windows (half an hour then hourly for a fault, eight hours for a printer coming and going), and the one catch-up line. It decides per chat whether the news is a message (a one-to-one chat) or a line inside a printer's message (a group). Never progress. |
| `internal/bot/` | **The conversation.** `registry.go` (the command table), `runner.go` (the long poll, the offset, who is allowed, and a plain message drawing the fleet), `chat.go` (the context a handler gets, the short ids, the words), `view.go` (every screen), `board.go` (the console and one message per printer), `commands.go` (the six commands and the card), `callbacks.go` (the callback grammar), `actions.go` (pause, resume, stop and the nonce), `dialogs.go` (the machine's own questions, answered from the chat), `repaint.go` (keeping the messages current, and asking for the ones that carry news), `outstanding.go` + `memory.go` (what this process sent, and what it saw), `profile.go`, `auth.go` (the allowlist), `door.go` (join requests), `guard.go` + `device-states.json` (which verbs a state accepts). |
| `internal/store/` | **The module's own document**: schema version 5, allowlist, removals, join requests, views (one console, one per printer), confirmations, alert volumes, mutes, what has been announced, the outbox of undelivered lines, the memory of what each printer was printing, the poll offset, the bus cursor. |
| `internal/telegram/` | An outbound-only Bot API client, and a queue that is per-chat rate limited and never waits. The token is scrubbed out of every error. |
| `docs/handoff.md` | The standing brief: what is built, what is measured, what is not proved, what is next. |
| `.github/workflows/release.yml` | Publishes to the marketplace on a released tag. Pins `core-ref: sdk/v0.1.0-beta.1`. |
| `scripts/rename-module.sh` | Changes the module identity in every place it appears, before the first publish only. |
| `scripts/refresh-states.sh` | Captures `device-states.json` from a live server (§5.3). |
| `install.sh` | **The generator's script, and stale.** It expects a Go toolchain on the host and a checkout at `/work/.core`. Do not trust it, do not "fix" it as a side errand, and do not cite it as documentation. |

## 4. Build and test

No Go on the host. Wrap the container command once and use it for everything:

```bash
build() {
  docker run --rm --user $(id -u):$(id -g) \
    -e HOME=/tmp -e GOCACHE=/tmp/gocache -e GOPATH=/tmp/gopath -e CGO_ENABLED=0 \
    -v ~/prusa:/work -w /work/telegram-printer-farm \
    golang:1.26.11 "$@"
}
```

The four gates. All four must be clean before a commit:

```bash
build go build ./...
build go vet ./...
build go test ./... -count=1
build gofmt -l .
```

`gofmt -l .` exits 0 while *listing* files, so read the list and not the status: any path printed is a
failed gate.

The race detector needs cgo, and cgo is off in the gate above, so it is its own run:

```bash
docker run --rm --user $(id -u):$(id -g) -e HOME=/tmp -e GOCACHE=/tmp/gocache -e GOPATH=/tmp/gopath \
  -e CGO_ENABLED=1 -v ~/prusa:/work -w /work/telegram-printer-farm \
  golang:1.26.11 go test ./... -race -count=1
```

The tests never touch a network, a printer or Telegram: they are fakes and `httptest` servers. A test
that needs a live instance belongs in `docs/handoff.md` as a manual check, not in the suite.

`.core` is a **gitignored relative symlink** to the Connect checkout (`ln -s ../prusa-connect .core`).
`go.mod` replaces the SDK with `./.core/sdk`, which is the path the marketplace builder makes for
itself; a sibling path like `../prusa-connect/sdk` builds on one machine and nowhere CI runs.

## 5. The platform facts that shape this code

### 5.1 Print start and print end are published, once per print, on a durable lane

`com.prusa.connect.device.job.started` and `…job.settled` arrive as `state`-class events with a
**resumable cursor** (`busapi.Subscribe{Resume}`), once per print. `job.settled` carries an `outcome` of
`finished` / `failed` / `cancelled` / `unknown`, the last progress, time printed and filament used.
`issues.changed` carries the whole issue list and the dialog; `record.changed` carries `connected` and
`retired`. Telemetry is the other lane: per-path, conflated, at-most-once, never stored.

Two rules follow and both are load-bearing:

- **Do not derive those transitions from polling.** A poll that sees a print for the first time cannot
  tell "it started" from "it was already running", and it will announce the wrong one.
- **Do not replay history on a start.** A start with no cursor begins at the head of the stream; a
  window that sets `Resync` is answered with **one** catch-up read of job history, never one message per
  missed print. A burst of "finished" messages at 06:40 for prints that ended at 02:10 is
  indistinguishable from news and teaches the operator to ignore the bot.

`internal/events` is the only follower of that lane, and `internal/notify` is the only decider of what a
chat hears.

### 5.2 `outcome: unknown` means "I don't know how it ended", never "failed"

A power cut reads exactly like this. `TestAnUnknownEndIsNeverAFailure` holds the message and
`TestAJobsLineNeverCallsUnknownAFailure` holds the screen.

### 5.3 The state guard is data, read from the host, not a rule written in Go

Whether a printer accepts `pause_print` is the host's answer, published at
`GET /api/v1/vocabularies/device-states` as a list of states, each with the verbs it accepts. Measured
on the reference instance: `pause_print` in `PRINTING` only, `resume_print` in `PAUSED` only,
`stop_print` in `PRINTING`, `PAUSED` and `ATTENTION`.

**A module has no way to ask for that table at run time**: the route is a person's HTTP surface, the
module has no address for it and no principal to ask with, and a module must not call the host's web
routes. So `internal/bot/device-states.json` is a **capture**, and `connectorapi.StateSet.Accepted` — the
SDK's own decision function — reads it. Encoding "pause is accepted in PRINTING" in an if-statement is a
second copy of a fact this build cannot see, and it is wrong the first time a firmware moves a verb.

Refresh it with `sh scripts/refresh-states.sh` (it takes a base URL and a connector name), re-run the
tests, and check the three verbs it prints per state against this section. A connector type the file does
not name gets **no** verb buttons, and `/help` says so.

The other half of the gate is `Device.Capabilities`, the resolved verb set, which is **per device and per
epoch**: a cached set describes a machine that may no longer be there, so it is read with the record at
the moment a card is drawn or an action taken.

### 5.4 The issue reason set is closed, and only one of them is an alert

`awaiting_operator` (error — a dialog is up) is the one that means a human is needed. `departed` (warning
— the session ended) is **a printer switched off overnight and is not an alert**. `disconnected`,
`frames_refused`, `telemetry_dropped` and `no_capability_profile` are the rest. A bot that alerts on
`departed` pages somebody at 02:00 every night.

### 5.5 Telegram's numbers, and why they shape the screens

| limit | value | what it costs here |
| --- | --- | --- |
| `callback_data` | **64 bytes** | A button **displays** a name and **carries** a short stable id: `bot.Code(deviceID)` (8 base32 chars of a digest), never a name, a path or a 36-byte device id. `TestEveryButtonCarriesAShortIDAndNeverAName` holds every screen to it. |
| one message a second per chat | ~1/s, bursts tolerated then 429 | `telegram.Queue` is per-chat rate limited and scans for the first ready job, so one busy chat does not block another. |
| message text | 4096 characters after entity parsing | screens are trimmed by `trim`, not refused. |
| `getUpdates` | offset must be persisted; queue kept 24 h | the offset is written **after** an update is handled, and the last handled id beside it, so a restart repeats rather than drops, and the repeat is deduped. |
| one poller per token | two callers split updates | one bot token per install; a second bot is a second BotFather token. |
| a bot cannot message a stranger | 403 | an admin must DM the bot once before an approval prompt can reach them; `door.go` says so in one line in the chat and logs the rest. |

## 6. The rules that cost real defects

- **The allowlist is the authorisation boundary.** A module acts as *itself*: `observe` and `operate` on
  the printers an administrator granted it. Connect never sees the person behind a button press, so
  everything between "a stranger found the bot" and "pause my printer" is this module's own allowlist.
  A leaked token plus a permissive list is remote control of a room full of moving machinery. Do not add
  a "first person to say hello wins" path, a pairing code, or a default-allow.
- **Every admin action re-checks the store at the moment it acts.** Not the state that drew the button:
  a person removed between the drawing and the press is not an admin because the keyboard said so.
  `isAdminAction` in `callbacks.go` is the list, and `TestANonAdminPressingAnAdminButtonIsRefused` is the
  proof.
- **The last admin cannot be removed.** A farm with no admin can never let anybody in again. Removing a
  *member* is never blocked by that rule — that is the case a real farm hits most often
  (`TestAMemberIsRemovedWithOneAdminPresent`).
- **A destructive action is a confirmation, in place, that names the cost.** Percent done, time left,
  what is loaded. "Are you sure?" is a speed bump.
- **A confirmation's nonce dies in sixty seconds, belongs to one chat, and is only good for the print it
  was drawn against.** `callback_data` survives for ever in a chat's history: a Stop button from Tuesday
  is pressable on Friday. The verb is also re-checked against **live** state immediately before it is
  sent — never against the state that drew the button.
- **A group's chat is not a log; a one-to-one chat is.** In a group a chat holds one console message and one
  message per printer, all edited, and news is a line inside the messages that show the printer. In a one-to-one
  chat the console is replaced by each command's answer and news arrives as a message, because a person talking
  to this bot on their own must be told, and Telegram announces a message and not an edit. Three separate
  attempts to make an edit count as an answer — 0.3.1, 0.3.2 and 0.3.5 — each came back from the operator's phone
  as "nothing happened". Do not restore either earlier model without his word: there were two, one message per
  event and one message for everything, and both are in `docs/messages.md` as history.
- **Never present a remembered value as now.** A printer that is not connected, or whose newest fact is
  older than `printer.StaleAfter`, says `not reporting` and how long. A terminal word (`FINISHED`,
  `STOPPED`) is a fact no later reading can retract, so it is held rather than cleared.
- **The store is written before the running document changes, or the route refuses.** A route that
  applies a change in memory and answers 2xx looks right until the next restart silently reverts it.
  `TestEveryMutatingRouteReachesAFileWrite` follows each route to the file.
- **A document from a newer release is refused by name**, quoting both versions, so a downgrade does not
  silently drop what it does not know. A version step writes *that version's* shape, not today's struct.
- **The token travels in the URL path**, so it is never logged, never stored, and scrubbed out of every
  error. `TestTheClientNeverPutsTheTokenInAnError` holds it.
- **Declaring a capability nothing uses is a lie in the one place an operator reads before granting.**
  `permissions` is `observe` and `operate` because the code reads the fleet and sends three verbs.
  `TestTheManifestAsksForOperateBecauseAVerbExists` holds the two together.
- **`egress` is a disclosure, not a firewall.** One entry, `api.telegram.org:443`, and `sends` has to be
  literally true of the code — including that the token travels in the request path.
- **The manifest version must be a bare `MAJOR.MINOR.PATCH`** and must equal `release` in `main.go`
  exactly. A prerelease suffix installs and then never starts, because the host compares the two as
  strings; three refusals in an hour and the platform switches the module off. A beta is a GitHub
  pre-release, not a version here.

## 7. Deliberate omissions

- **No snapshots, and no seam behind one.** A module cannot be handed a live still from a camera: the
  SDK's camera contract is for a module that *is* a camera, the device record carries no camera field,
  and a module may not call the host's camera web routes. The only workable path would be reading
  Connect's periodic snapshot recording out of a storage, which was deferred by the operator: "skip the
  camera — we can add that later if needed." There is therefore no provider interface, no button, and no
  `read_storage` or camera permission in the manifest. Do not add an unused tier for it: an unused seam
  is how the next agent concludes the feature works.
- **No start-a-print, no gcode, no tuning, no firmware, no object cancel.** Each needs a verb the
  operator's scope does not include, and each fails expensively on a phone.
- **Dialog answering is built, and it stays behind a confirmation.** A machine that asks something has its own
  buttons offered in the chat, answered through `core.command.dialog_action` with the button's index in the list
  the printer sent and its `dialog_id` as an integer. The second press names which button of which dialog it is
  about to press, because the labels are the machine's and a wrong one costs a print. There is no `/dialog`
  command: the keys exist only on a card whose printer is asking.
- **A plain message is answered with the fleet.** Anybody on the allowlist who types something that is not a
  command has the farm drawn into the console. Silence there read as a broken bot, which is exactly how the
  operator reported it. A stranger's message is unchanged: it is the door and nothing else.
- **No webhook, no listening port.**
- **No `/pause`, `/stop`, `/resume` commands.** A destructive action behind Telegram's command
  autocomplete is a design fault; those live behind buttons that exist only when the printer accepts the
  verb.

## 8. Renaming the module

The identity is one string in four places — folder/repo name, `go.mod` module path, the hardcoded fault
domain in `faults.go`, and `name:` in `module.yaml` — plus every import path and the namespace the host
derives. `scripts/rename-module.sh <new-name> [owner]` does all of it at once and refuses when the tree
is already a published repository, because the namespace becomes the module's **route prefix** once
installed and changing it breaks every installed instance.

## 9. When this file is wrong

If an instruction here contradicts what the running system actually does, say so plainly and cite the
evidence: a contract describing a system that no longer exists is the defect, not the system. Facts
measured on a live instance are dated where they are used (§5), so a stale one can be spotted and
re-measured.
