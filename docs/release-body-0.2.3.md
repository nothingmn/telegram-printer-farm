# Telegram printer farm 0.2.3

A patch release with three fixes, all of them things a person using the bot could meet.
Nothing about the farm board, the printer cards or the settings changes.

## Upgrading

Install 0.2.3 over 0.2.2. Your settings, the allowlist, the chats you bound, the pending
requests, the message each chat holds and every printer's granted control are all kept.

**One thing to check after upgrading**, because it was a fault in 0.2.2: if somebody who is
not an admin has ever pressed a button in a private chat with this bot, look at who it
speaks in. In 0.2.2 that chat could have been registered as an audience at a restart, and
it will keep receiving notifications. `/people` shows who is admitted, and the chats list
in the module's settings shows where it speaks; remove any chat that should not be there
with `DELETE /api/v1/modules/<namespace>/chats/<chat id>`.

## What changed

**Only an admin makes a chat an audience.** 0.2.2 fixed this for commands, then registered
every chat that held a saved screen at start-up — which is the same hole by another door: a
member's private chat, left with a stale board on it, began receiving the farm's
notifications after a restart. That repair is removed. An admin sends any command in the
chat that should be told; a member's chat is answered and never registered.

**A failed read no longer quotes the server.** When the job history or a printer's record
could not be read, the chat used to carry the server's own error text. It now says the
server could not answer and suggests trying again; the text itself goes to the log, which
is where an operator looks for it.

**`sends` is honest about the grant request.** A printer this module may read but not
control shows the exact request an administrator can paste, and that request carries this
module's own principal. The manifest now declares it alongside printer ids, so nothing
leaves the server that the install prompt does not name.

## What it sends to Telegram

Printer names and ids, states, progress, time left, file, material, temperatures, z height,
dialog and refusal wording, outcome, printed time, filament, this module's principal, and
the ids, names and usernames of admitted and waiting people. The token is in the request
path. Nothing else leaves your network, and the extension listens on no port of its own.
