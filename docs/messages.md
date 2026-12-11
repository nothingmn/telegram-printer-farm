# The message model

One console per chat, one live message per printer, and — in a one-to-one chat — news as a message of its
own. In a group, news stays a line above the card. Read this before changing anything that draws or
notifies: it is the authority, and it replaced both of the models before it.

Decided 2026-12-11 by the operator, after the chat had been re-shaped three times in one evening.

## What a chat holds

| message | what draws there | how it is found |
| --- | --- | --- |
| the console | the menu, `/fleet`, `/jobs`, `/alerts`, `/people`, `/help`, every screen a command produced | the view whose `device` is empty |
| one per printer | that printer's card, the confirmation for a verb on it, the sentence the verb earned, the page for a machine that has left the farm | the view whose `device` is the printer's id |
| news, in a one-to-one chat only | one message per event: started, resumed, finished, failed, cancelled, needs you, went away, came back | nothing keeps it. It is a message, and the chat is its record |

A view is the store's record of one message: `chat_id`, `message_id`, `screen`, `device`. Because `device`
is part of the key, a chat's console and its cards are separate rows, and setting one never touches
another.

## The split that matters

**A one-to-one chat is a conversation; a group is a board.**

| | one-to-one | group |
| --- | --- | --- |
| a command's answer | a fresh console is posted and the one it replaces is removed, so the answer is where the person is looking | the console is edited in place |
| news | a message of its own | a line inside the message that shows the printer |
| a word that is not a command | the fleet, as a message | the console refreshed, nothing posted |

Telegram announces a message and says nothing when a message is edited. In a group the board is read in
place and a message per event would bury the conversation, so edits are right there. In a one-to-one chat
the bot *is* the conversation: an edit lands above whatever the person is looking at, which is how a module
that was working perfectly came to read as dead — three times, from the operator's phone, on 2026-12-11.

The cost, stated: a one-to-one chat grows by one message per event. That is the trade the operator chose
over a chat that never grows and never tells him anything.

## How a screen ends up in the right message

- **Which message** is decided by the `Page` the builder returns. A page with a `Device` is drawn in that
  printer's message; a page with none is drawn in the console.
- **Which message a press came from** is decided by the callback's message id: `Chat.device()` asks the
  store which view that id is, and the answer only picks the key a repaint is coalesced under.

## Who paints, and when

- **A command or a press** paints what it was asked for, once. In a one-to-one chat that paint is a fresh
  console (`Chat.Fresh`); everywhere else it is an edit.
- **A word that is not a command** refreshes the fleet: as a message in a one-to-one chat, an edit in a
  group.
- **The repainter** keeps the messages that show a reading current. It is marked from the platform's
  durable event and from a scan every ten seconds that compares each printer's reading with the one its
  messages last drew. It paints at most one message every five seconds, and the board skips an edit whose
  text and keys would be byte-identical. The repainter never sets `Fresh`: a printer changing must not
  delete and repost a message under somebody's thumb.
- Only three screens are repainted: a printer's card, the page for a printer that has gone, and a console
  showing the fleet or the alerts.

## News

`internal/notify` decides what is news. For each chat that wants it, `post` writes a row in the store's
`outbox` **and then**:

- **a one-to-one chat**: sends the sentence as a message, and drops the row when Telegram accepts it. A send
  that fails (429, timeout, 5xx) leaves the row, and the next start replays the message — one message, late,
  rather than one that never arrived.
- **a group**: asks the board to redraw that printer's message. The board draws the rows still inside their
  window above the card, and drops each row after the edit returns.

**A one-to-one chat is not sent the line as well.** It received the news as a message, and drawing the same
sentence above the card as well made one filament dialog read twice in the chat. The board asks the same
question the notifier did — is this chat sent messages? — and draws nothing above the card when it is.

**Every message that shows a printer carries that printer's lines** in a group, so a chat never holds two
cards that disagree. The memory they are read from is keyed by the chat and the **printer**, so whichever
message paints first, the second still finds the line.

The consequences worth knowing:

- A row survives a kill between the write and the send: the next start replays it.
- A line this process has already drawn into a group's card is memory, so a restart clears it. That is cheap
  and deliberate — and it is why the card carries the machine's own question itself rather than relying on
  the line above it.
- A message is 4096 characters and a fleet of ten printers is close to it, so lines are measured against the
  room a screen leaves.

### What repeats, and how often

| news | how often |
| --- | --- |
| started, finished, failed, cancelled | once per print, and a progress number is never news |
| needs you | at most every 30 minutes for the first two hours of one dialog, then hourly, until it is answered |
| went away, came back | at most once per printer per eight hours, in both directions, whatever the machine does in between |
| a print already running when the module starts | not announced. The gap is reconciled from job history with one catch-up line |

An event never becomes a message because it is repeated: the windows are applied before anything is
written, so a flapping machine says three things a day and not three hundred.

## The pin

A printer's message is pinned once, when it is posted. The console is not pinned. A refusal is logged once
per chat and never fails the paint. Nothing is ever unpinned.

## A message somebody deleted

An edit answers `message to edit not found` when the message is gone, and the board treats that as a
creation: one replacement is posted, its id recorded. Any other failure is not a reason to post, because a
network blip that posted would leave a stale copy above the real one. Telegram tells a bot nothing when a
person clears their history and an edit to a hidden message still succeeds, which is why asking for a card
posts a fresh one.

## Where the ids live

In the module's own store, in the document the data grant names. An instance granted no writable directory
cannot remember an id, so every screen is a new message there; the module says so once in the log.

## Schema

Version 6. The step from 5 adds `heard`: when this module last heard from each printer, so a printer already
away when the process starts is not dated from the start. The step from 4 emptied the `outbox`, because a
0.2.x row named no printer and had no message to be drawn in.

## Tests to read first

`internal/bot/messages_test.go` holds the screens: one message per console and per printer over a lifecycle,
two printers edited only for their own changes, a press drawn where it was pressed, a deleted card reposted
once, a pin attempted once, every id kept across a reopen.

`internal/notify/attention_test.go` holds the split: a finished print and a printer going quiet are messages
in a one-to-one chat and lines in a group, a return closes an absence that was mentioned, and a fault repeats
on the half-hour ladder and not before.

`internal/notify/attention_key_test.go` holds the repeat windows.
