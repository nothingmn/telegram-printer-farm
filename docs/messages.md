# The message model

One console per chat, one live message per printer, and a line above a card when something happened.
This is the shape 0.3.0 gave the chat, and everything about where a screen lands follows from it.
Read this before changing anything that draws.

## What a chat holds

| message | what draws there | how it is found |
| --- | --- | --- |
| the console | the menu, `/fleet`, `/jobs`, `/alerts`, `/people`, `/help`, every screen a command produced | the view whose `device` is empty |
| one per printer | that printer's card, the confirmation for a verb on it, the sentence the verb earned, the page for a machine that has left the farm | the view whose `device` is the printer's id |

A view is the store's record of one message: `chat_id`, `message_id`, `screen`, `device`. Because
`device` is part of the key, a chat's console and its cards are separate rows, and setting one never
touches another. That is the whole of "several views per chat" — the on-disk shape did not change
for it, since a card already recorded its device.

Nothing is posted twice. A screen is drawn by `Board.Paint`, which edits the message the view names
and posts one only when there is no usable message to edit.

## How a screen ends up in the right message

There are two halves, and they answer different questions.

- **Which message** is decided by the `Page` the builder returns. A page with a `Device` is drawn in
  that printer's message; a page with none is drawn in the console. The screen is the authority, not
  the message a press arrived on, so a card from a stale button still lands on the card.
- **Which message a press came from** is decided by the callback's message id: `Chat.device()` asks
  the store which view that id is, and the answer only picks the key a repaint is coalesced under.
  A press that lands on the console, or on a message the store never recorded, draws in the console.

That is why a confirmation, the outcome of the verb, and the card under them can all be in one
message without any handler knowing about the others.

## Who paints, and when

- **A command or a press** paints what it was asked for, once. This is the old path and it is
  unchanged except that it now targets a message instead of replacing the chat's only one.
- **A message that is not a command** refreshes the fleet in the console. Somebody on the list who
  types a stray word is asking whether anything is alive, and silence is the one answer that reads as
  a broken module; a word with nothing behind it costs no edit, because the board skips a screen whose
  bytes have not changed.
- **The repainter** keeps the messages that show a reading current. It is marked from two lanes: the
  platform's durable event about a printer, and a scan every ten seconds that compares each
  printer's reading with the one its messages last drew. It paints at most one message every five
  seconds, and the board skips an edit whose text and keys would be byte-identical, so a print
  reporting every two seconds is one edit every so often and usually none.
- Only three screens are repainted: a printer's card, the page for a printer that has gone, and a
  console showing the fleet or the alerts. Everything else on a console is a moment somebody asked
  for and is left alone until the next command. That is what keeps a printer's change off a help
  screen, and it is why the console does not flicker while a farm prints.

## The line above a message

A notification is not a message any more. `internal/notify` decides what is news, writes a row in
the store's `outbox` and asks for the messages that show that printer to be repainted; `internal/bot`
draws the rows that are still inside their window above them, drops them from the store after the
edit returns, and keeps the text in memory until the row's own `until` moment passes.

**Every message that shows a printer carries that printer's lines**, so a chat never holds two cards
that disagree. The printer's own message carries them; the console carries them while it is showing
something that names a printer — the fleet, which lists every one of them, or the alerts screen, which
groups them. The memory they are read from is keyed by the chat and the **printer**, not by the
message, so whichever of the two paints first, the second still finds the line, and one row is taken
up once however many messages show it. A screen that names no printer carries nothing.

The consequences worth knowing:

- A line survives a kill between the write and the paint: the next start replays the row and the
  paint that carries it removes it.
- A line that this process has already drawn is memory, so a restart clears it. That is deliberate
  and cheap; the alternative is a second record on disk for five minutes of news.
- A message is 4096 characters and a fleet of ten printers is close to it, so the lines are measured
  against the room a screen leaves. A line that does not fit is left out and its row left in place
  for a paint with more room, rather than a screen Telegram refuses.
- **An edit does not notify.** Telegram buzzes for a message, not for an edit, so a chat on 0.3.x is
  silent about prints. That is the operator's decision, not an oversight; it is in the changelog.

## The pin

A printer's message is pinned once, when it is posted, so the cards stay at the top of the chat. The
console is not pinned. A refusal — the bot may not manage pinned messages in that chat, or the chat
is at its pin limit — is logged once per chat and never fails the paint: the message is posted and
edited regardless. Nothing is ever unpinned, because an old card that stays pinned is the same card,
still current.

## A message somebody deleted

An edit answers `message to edit not found` when the message is gone. The board treats that as a
creation: one replacement is posted, its id is recorded, and every later paint edits it. Any other
failure (a timeout, a 429, a server error) is *not* a reason to post, because a network blip that
posted would leave a stale copy of the card above the real one.

## Where the ids live

In the module's own store, in the document the data grant names. An instance granted no writable
directory cannot remember an id, so every screen is a new message there; the module says so once in
the log and the README says so before an operator installs without `needs.data`.

## Schema

Version 5. The step from 4 empties the `outbox`, because a 0.2.x row names no printer and has no
message to be drawn in, and changes nothing else. Views need no step: a row with a device is read as
that printer's message and a row without one as the console.

## Tests to read first

`internal/bot/messages_test.go` is the acceptance suite for this model and each test names the rule
it holds: one send per console and per printer over a whole lifecycle, two printers edited only for
their own changes, a command touching no card, a notification that sends nothing, a line that expires
without a restart, a press drawn in the message it was pressed on, a deleted card reposted once, a
pin attempted once, and every id kept across a reopen.
