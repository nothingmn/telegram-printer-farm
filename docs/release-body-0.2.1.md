# Telegram printer farm 0.2.1

A patch release. The farm board, the printer cards, the notifications and the settings are
the ones you already have; what changed is what the buttons ask before they move a machine,
who may read the allowlist, and which chats the bot treats as its own.

## Upgrading

Install 0.2.1 over 0.2.0. That is the whole of it:

- Your settings, the allowlist, the chats, the pending requests and the message each chat
  holds are all kept. There is no migration to run and nothing to re-enter.
- The per-printer `operate` grants are kept too. **You do not have to grant control again**;
  the printers whose cards show buttons in 0.2.0 show them in 0.2.1.

## What changed

**Pausing and resuming ask first.** The card now offers `[Pause it]` / `[Keep printing]`, or
`[Resume it]` / `[Leave it paused]`, and pressing the verb draws that confirmation instead of
moving the machine. In a group chat the buttons are visible to everybody, so one person's tap
used to be able to pause a print the whole staff was watching. The confirmation belongs to the
person who asked for it, expires after sixty seconds, and is tied to the print it was drawn
against — a press from somebody else, a press after the minute, or a press after that print
has finished sends nothing and says so.

**The allowlist is no longer readable by any signed-in viewer.** `GET /status`, `GET /people`
and `GET /chats` now answer only a caller the server says may configure this module. Those
routes carry Telegram ids, names and usernames — who has been let into the farm and who is
waiting at the door — and the server's own roles are the thing that decides who may read them.
If you gave somebody a viewer account on this server and they used the module's page to see who
was in the farm, they will now be refused — `DENIED`, and nothing in the body. The board in
Telegram is not affected: everybody on the allowlist sees and uses every printer exactly as they
did, because the bot's own conversation is not an account on the server.

**Only an admin decides which chats the bot speaks in.** A chat becomes an audience for the
farm's notifications when an admin types a command in it or presses one of its buttons. A
member's command is answered exactly as before, but their private chat no longer becomes a
place every notification is sent.

**A waiting person is told nothing about who runs the farm.** When no administrator can be
reached privately — a bot may not open a conversation with somebody who has never messaged it —
the line in the waiting person's chat says what an administrator has to do, and names none of
them. Which admin could not be reached, and why, is in the module's log.

**Server and host error text stays out of the chat.** A message now says what happened —
`The printer's record could not be read, so nothing was sent.` — without quoting the fault's
own sentence. The fault is in the log, where the operator can read it.

## Under a rate limit

Telegram limits how often a bot may rewrite one message, and the board is a message this
extension rewrites. It now does so at most once every ten seconds, and if Telegram ever
answers "too many requests, retry after N" the wait applies to everything the bot would
send — a print finishing included — rather than being absorbed by the one call that earned
it. You do not have to do anything about this; it is here so that a quiet spell is
understood for what it is.

## What it sends to Telegram

Printer names and ids, states, job progress and time left, file name, material, temperatures and
their targets, z height, the wording of any dialog a machine is waiting on and of any command it
refuses, how a print ended, how long it took and how much filament it used, and the ids, names
and usernames of the people you admitted and of those waiting to be let in. The token travels in
the request path over HTTPS. Nothing else leaves your network, and the extension listens on no
port of its own.
