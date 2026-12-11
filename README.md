# Telegram Printer Farm

A Prusa Connect module that puts a printer farm in a Telegram group: one console message, one live
message per printer, pause and resume, and stop behind a confirmation that names what it costs.

It is a service module — one Go process, no page in the app — and it talks to exactly one host outside
Connect: `api.telegram.org:443`, outbound, no webhook, no listening port.

## What it does

- **One console, one message per printer.** Every command is answered by editing the chat's console:
  the menu, the fleet, the prints that ended, the alerts, the people, the help. Each printer gets a
  message of its own, posted the first time you open it, pinned at the top of the chat, and edited
  from then on. Nothing accumulates, and the history stops growing on its own.
- **`/fleet`** — every printer the module may see, one line each: the state word the printer
  published, then what is measured beside it — temperatures against their targets, no filament
  loaded, the print it was standing between — and `not reporting` with how long when nothing has
  been heard from one.
- **A printer's card** — tap a name: state, file, material, percent, time left, temperatures, and the
  controls the printer's own state accepts. `[Pause]` while printing, `[Resume]` while paused, `[Stop]`,
  `[⟳ Refresh]`. An open card follows the machine: it is repainted as the print moves.
- **`[Stop]`** — rewrites the card into a confirmation that names the cost (how far the print has got,
  how long is left, what is loaded). `[Stop it]` carries a nonce that dies in sixty seconds and is only
  good for the print it was drawn against.
- **A line when something happens** — a print starting, a print ending (finished, failed, cancelled,
  or *I don't know how it ended*), and a printer that needs a person. It is a line held above the
  message that shows that printer for five minutes and then dropped, never a message of its own: above
  the printer's card, and above the console too while that is showing the fleet or the alerts.
  **Telegram does not notify for an edit, so a phone does not buzz for any of it** — see *What it
  deliberately does not do*. Never progress, never a printer that merely went quiet as an alert.
- **Any other message gets the fleet.** Type a word that is not a command and the console redraws the
  farm where it stands, rather than the chat staying silent; a word with nothing changed behind it
  costs no edit at all.
- **`/jobs`** — the last ten prints that ended. **`/alerts`** — everything, errors only, or off, per
  chat. **`/people`** — who is waiting to be let in and who is in (admins only). **`/help`** — what the
  bot is and why a button is missing.
- **The door** — a stranger who messages the bot becomes a join request: every admin is asked, in a
  private message, with `[Let in]` and `[Deny]`. Nothing happens until an admin answers.

A press is answered in the message it was pressed on: a confirmation under a printer's card, and the
sentence that verb earns, both stay in that printer's message. A command typed in the chat is answered
in the console.

Two roles and no more. An **admin** may admit and remove people. A **member** controls every printer.
There is no per-printer and no per-action permission. Identity is the numeric Telegram user id and
nothing else, because a username changes and is not unique over time.

## Installing gives reading. Control is a second grant, on each printer.

Read this before the install steps, because it is the part the install command cannot do for you.

Installing the module gives it **read access**: it sees the printers, their readings and the prints that
ended, and it draws every screen. It does **not** give it control. Connect deliberately refuses to hand a
module the operator role on the organization — a module holds the viewer role there and no role above it —
so pause, resume and stop are a separate grant, written by a signed-in administrator, on each printer that
person chooses to make controllable. The install output says so in a line that is easy to skim past:

```
not granted operate. It needs the operator role on the organization, and a module holds the viewer
role there and no role above it. It may still ask whether a person may operate
```

That line is not an error and nothing failed: it is the platform saying the control grant was recorded and
withheld, on purpose, so that a module cannot arrive already able to stop a print. Until somebody writes
the grant for a printer, that printer's card shows the printer — its state, progress and temperatures —
with no buttons on it, and one sentence saying who can fix it. So nobody presses a button that cannot work.

Write it one printer at a time, signed in to Connect as an administrator, with `<printer id>` replaced by
the id the card itself names:

```bash
curl -s -X POST "$CONNECT/api/v1/grants/device/<printer id>" \
  -H 'content-type: application/json' \
  -d '{"relation":"operator","subject":"sink:telegram-printer-farm"}'

# read it back — the only proof short of pressing a button
curl -s "$CONNECT/api/v1/grants/subject/sink:telegram-printer-farm/direct"
```

`$CONNECT` is the instance's own address — `http://127.0.0.1:8080` on the machine that holds it.
`sink:telegram-printer-farm` is this module's principal: `sink:` and the module's name, which is what a
module's own calls run as. The grant is picked up within a minute and nothing has to be restarted; a
`DELETE` on the same path takes it back, and removing the module takes every grant with it.

Nobody has to look a printer's id up: the card of a printer this bot may not control prints this same
request with that printer's own id already in it, ready to copy out of the chat.

## Installing it

Nothing is published yet, so this is the local path: build a release directory, install it into the
Connect container, restart the core. The marketplace route is a release whose tag ends with the
version in `module.yaml`.

### 1. Make the bot, at @BotFather

1. Open Telegram, start a chat with **@BotFather**, send `/newbot`.
2. Give it a display name (`Garage farm`) and a username ending in `bot` (`robs_farm_bot`).
3. Copy the **token** it prints — `123456789:AA...`. Treat it as a password: it is the whole of what
   stands between a stranger and your printers if it leaks.
4. **Leave group privacy mode on.** It is on by default; `/setprivacy` shows it and turns it off. With
   privacy on the bot receives the commands addressed to it (`/fleet`, `/start@robs_farm_bot`) and its
   own button presses, and *not* the rest of the group's conversation. This bot answers commands and
   buttons only, so privacy on is exactly what it needs — and privacy off would hand the bot every
   message your staff type, for no gain.
5. **Add the bot to the group** your staff already use. It needs no admin rights in the group.

### 2. Find your own numeric id

In Telegram, start a chat with **@userinfobot** and send it anything. It answers with your numeric id
(`123456789`). That number is your identity to this bot; your username is not, and never will be.

### 3. Message the bot once, privately

Open a private chat with your bot and send `/start`. A bot may not open a conversation with somebody who
has never messaged it — Telegram refuses with a 403 — so until you have done this the bot cannot send you
the approval prompt, and a stranger's request will only reach the log.

### 4. Install the module

Build a release and install it from inside the Connect container, with the token and your id in a
settings file. Keep that file out of the repository: it holds a secret.

```bash
# on the host that holds the Connect checkout: a release directory
CGO_ENABLED=0 go build -o dist/telegram-printer-farm_linux_amd64 .
cp module.yaml dist/module.yaml
cp openapi.json dist/openapi.json
(cd dist && sha256sum module.yaml openapi.json telegram-printer-farm_linux_amd64 > checksums.txt)

# the settings, in a file nobody commits
python3 - <<'EOF'
import json
json.dump({
    "bot_token": "123456789:AA...",
    "admin_user_id": "123456789",
    "farm_name": "Garage farm",
    "read_every": "15s",
}, open("/tmp/farm-settings.json", "w"))
EOF

# into the container, as the user the core runs as, then install and restart
docker cp dist prusa_connect:/config/releases/telegram-printer-farm
docker cp /tmp/farm-settings.json prusa_connect:/config/releases/telegram-printer-farm/
docker exec -u 10001 prusa_connect sh -c 'cd /config/releases/telegram-printer-farm && sha256sum -c checksums.txt'
docker exec prusa_connect /prusa_connect module add \
  github.com/nothingmn/telegram-printer-farm@0.3.12 \
  -from /config/releases/telegram-printer-farm \
  -settings /config/releases/telegram-printer-farm/farm-settings.json \
  -approve
docker restart prusa_connect
rm /tmp/farm-settings.json
```

`-approve` writes the module's `observe` grant — the reading — and records `operate` without granting it.
The line about `operate` in the output is the one above, and the grant that makes the buttons work is
written per printer by an administrator, as the section before this one says.

### 5. Bind the group

In the group, send `/start` — as the admin whose id you installed. That is what records the group as a
chat the bot speaks in: the console lives there and a printer's message is posted there the first time
somebody opens that printer. `/fleet` then shows the printers, and a printer's name button opens its
card in its own message at the top of the chat.

### 6. Then let people in

Anyone else taps `/start` in the group or sends the bot a message. You get a private message with their
name, their @username and their numeric id, and `[Let in]` / `[Deny]`. Approving writes them onto the
list with your id beside theirs; denying is remembered for a day so they cannot ring the doorbell again.

## What it deliberately does not do

- **No snapshot button.** A module cannot be handed a live still from a camera — the camera contract is
  for a module that *is* a camera, and a module may not call the host's camera routes. The only path
  would be reading Connect's periodic snapshot recording out of a storage, and that was deferred. There
  is no button for it, no seam behind one, and no camera or storage permission declared.
- **No starting a print.** Choosing a file on a phone is eight hours of the wrong material if it goes
  wrong.
- **No raw gcode, no tuning, no firmware.** They need `opaque_payload` or `configure`, and a phone
  keyboard is the worst possible input for any of them.
- **No free text to a printer.** A printer that needs a person raises a line on its card with the
  machine's own buttons under it; pressing one is confirmed first, only an admin may, and the live
  question is re-read before anything is sent, so a button that has moved on is refused rather than
  guessed at. What the module never does is send words somebody typed to a printer.
- **No progress messages.** A farm of eight printers would send fifty a day.
- **No buzz for the farm.** Telegram notifies for a message it receives, and not for an edit, so a chat
  that holds one message per printer is told about a print silently: the line is above the card when
  somebody looks, and no phone rings for it. This was chosen deliberately — a message that arrives once
  and is then stale was worth less than one that is always current — and a phone now buzzes only for
  something a person sent. If a buzz for a finished print matters more than a current card, that is the
  trade to reopen, and it is one line in the changelog to reverse.

## Where its state lives

The module keeps one JSON document in the writable directory the install grants it: who may use the bot,
the join requests, each chat's console and the card of every printer it has been shown, the long poll's
place, the bus cursor, the stop confirmations and the news that has not been drawn into a printer's
message yet. It survives a restart and an upgrade, because a settings save is a restart and a saved
conversation must not be the only record of who is allowed.

It does **not** survive `module purge` or a fresh install. Back it up from the container's
`/config/config.d/…/data/telegram-printer-farm.json` if the allowlist matters to you.

## Building and testing

There is no Go on the host and none may be installed: every build and every test runs in a container.

```bash
docker run --rm --user $(id -u):$(id -g) \
  -e HOME=/tmp -e GOCACHE=/tmp/gocache -e GOPATH=/tmp/gopath -e CGO_ENABLED=0 \
  -v ~/prusa:/work -w /work/telegram-printer-farm \
  golang:1.26.11 go test ./... -count=1
```

The four gates are `go build ./...`, `go vet ./...`, `go test ./... -count=1` and `gofmt -l .`, and all
four must be clean. `AGENTS.md` has the wrapping and the reasons. `docs/handoff.md` is the standing brief.

`.core` is a gitignored relative symlink to the Connect checkout (`ln -s ../prusa-connect .core`),
because `go.mod` replaces the SDK with `./.core/sdk` — the path the marketplace builder makes for
itself.

## Errors

Every refusal the routes give carries a code in the `problem+json` body, and every code starts with
`com.github.aux.nothingmn.telegram-printer-farm`. `faults.go` lists them with what went wrong and what a
caller can do. A client should branch on the code; the English title is for people and may be reworded.
