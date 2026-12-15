# Changelog

What an operator sees change when they upgrade this module, newest release first.
`version:` in `module.yaml` is the newest heading below.

Write the entry in the same change as the code. One bullet per behaviour a person
outside this repository can observe: a route, a setting, a screen, a refusal. Name
the route and the setting key, never a function or a file.

## 0.4.7 - 2026-12-11

### Fixed

- A bot token that is not the shape @BotFather prints is refused at the start instead of being held. A
  token carrying a quote, an angle bracket or a stray percent sign is escaped by the URL machinery before
  it reaches an error, where scrubbing the exact string cannot find it, so it could appear in the status
  route's last error and in the log.
- The bot token is scrubbed from every error line in every shape it arrives in: as typed, as the URL
  machinery escapes it, and as whatever follows `/bot` in an address. The check on the declared host was
  the one path that returned its text unscrubbed.
- Deny now denies. Both of its buttons sent `dn`, which is the verb a dialog's Cancel answers to, so a
  press did nothing at all.
- A module the operator granted no directory no longer gives the long poll an interface holding a nil
  store, which panicked at the start.
- The manifest's summary names the two verbs the code sends beyond pause, resume and stop: resetting a
  wedged machine, and answering the printer's own dialogs.

## 0.4.6 - 2026-12-11

### Fixed

- A printer that drops is announced as not reporting whatever its last word was. A machine that had
  finished or been stopped was never announced as gone, so unplugging it produced silence for as long as
  it was away and then a bare "reporting again" with no absence in front of it. A connected printer whose
  readings merely stop moving is still not announced — that is an idle machine, not a missing one.
- A verb the printer accepted and did not act on now counts as a stuck machine, and Reset is offered
  where the printer declares it. Resume was accepted twice while the machine stayed paused, and the card
  offered nothing but Stop.

## 0.4.5 - 2026-12-11

### Changed

- A news message now travels on the queue's notification half. A full queue discards a board repaint to
  make room for it instead of refusing the news, which is what the queue was designed to do and what
  nothing was using.
- The failed count on the status route now includes a message that Telegram refused after the queue took
  it. It used to count only a refusal at the queue, so a message that never arrived could read as sent.

## 0.4.4 - 2026-12-11

### Changed

- A piece of news is said once in a one-to-one chat. It arrives as the message that buzzes, and it is no
  longer also drawn as a line above the printer's card, which is what made one filament dialog read twice
  in the chat. A group is unchanged: it has no messages, so the line above the card is where its news lives.

## 0.4.3 - 2026-12-11

### Fixed

- A question the printer has answered stops being asked. The card kept saying "the filament doesn't
  match what the G-code asks for" hours after the filament was changed and the print had started,
  because the module merged each reading into the one before it and a dialog that closes simply leaves
  the tree the platform reports. The reading now replaces the tree, so a path the printer has taken
  away goes with it.

## 0.4.2 - 2026-12-11

### Fixed

- A word in a one-to-one chat that is not a command is answered once. It used to edit the old console and
  post a copy of the same farm a moment later; now the answer is a single fresh message.
- An answer posted at the bottom of a one-to-one chat can no longer be overtaken by a repaint of the message
  it was replacing.
- The catch-up line after a lost event stream now arrives in every chat. In a group it named no printer, so
  there was no message to carry it and it was written and never seen.
- A message that could not be sent is replayed for six hours, like a line. Its record used to expire after
  five minutes, so a restart later than that dropped it silently.
- The finished line no longer names an estimated mass. Turning a length of filament into grams assumes a
  diameter and a density the module cannot see, so it says the file and how long the print ran.
- A chat bound by an earlier release now records whether it is one person or a group the first time it is
  spoken to, which is what decides whether news is a message or a line.

## 0.4.1 - 2026-12-11

### Fixed

- A message's record is kept until Telegram has taken the message, not until it was handed to the
  send queue. In 0.4.0 the row that promised a message was removed a moment early, so a process
  killed between the queue and the send lost it silently. The row now goes on delivery, as a line's
  always has, and a message that fails to send is replayed at the next start.

## 0.4.0 - 2026-12-11

### Changed

- Every event is a message in a one-to-one chat. A print starting, finishing, failing or being cancelled,
  a printer needing a person, and a machine going away or coming back each arrive as a message of its own,
  so the phone tells you and the chat keeps a record you can scroll back through. In a group the same news
  stays a line inside the message that shows the printer, because a board is read in place and a message
  per event would bury the conversation.
- A printer needing a person repeats at most every 30 minutes for the first two hours of one dialog, then
  hourly, until it is answered. It used to repeat every ten minutes for ever.
- A command in a one-to-one chat is still answered where you are looking: the answer replaces the previous
  console. A group's console is edited in place.

## 0.3.12 - 2026-12-11

### Fixed

- The card of a printer that is waiting on a person says what the machine is asking. It read
  only "attention", with the right buttons under it and nothing saying what they answered,
  because the sentence lived in the news line above the card — and that line is memory. A module
  restarted five minutes after a dialog appeared left the card blank of the question. The card
  now carries the machine's own words, or the fault table's sentence with the code, for as long
  as the printer is asking.

## 0.3.11 - 2026-12-11

### Changed

- A printer going away, and a printer answering again, arrive as a message in a one-to-one
  chat, so the phone tells you. They were a line inside the printer's message, and Telegram
  announces no edit: the news was written and nobody saw it. A group keeps the line, because
  its board carries the news in place and a message per printer per wobble is a chat nobody
  can follow. The eight-hour window still applies in both directions.
- A chat learns whether it is a person or a group every time it is spoken to, so a chat bound
  by an earlier release stops being an unknown.

## 0.3.10 - 2026-12-11

### Fixed

- A printer that answers again is mentioned even when its absence was never mentioned. A
  machine already away when the module started has no departure line to close, and
  power-cycling it should still earn "reporting again" rather than silence. Both directions
  now share one rule: once per printer per eight hours, whatever it does in between.

## 0.3.9 - 2026-12-11

### Changed

- A printer that answers again closes the absence that was announced. If the chats were told
  it had stopped reporting, they are told it is reporting again, and if its absence was never
  mentioned — a machine that dropped and came back inside the eight hours, or one already away
  when the module started — the return says nothing. A line about a printer coming back reads
  as news only when the line about it going away was read.

## 0.3.8 - 2026-12-11

### Changed

- A printer that stops reporting is written into the message that shows it once, and not
  again for eight hours, however often it comes and goes. A machine whose network wobbles
  used to earn a line every time it dropped; now it is mentioned at most three times a day,
  which is what a flapping printer is worth. The record of when it was last mentioned lives
  in the module's store, so restarting the module does not reset the window.
- A printer that comes back is not announced. Its card already says it is reporting, and a
  buzz about a machine returning is a buzz about nothing.

## 0.3.7 - 2026-12-11

### Fixed

- A printer that is away is dated from when it was last heard, not from when the module
  started. A restart used to re-date every absent printer from the moment the process came
  up, so a machine that left at 00:36 read as "last heard 7m ago" seventeen hours later, and
  the temperatures written beside it looked like readings taken minutes ago. The moment a
  printer was last heard is now written down every half minute while it is connected (store
  schema 6, which upgrades in place), and a document from an earlier release falls back to
  the last print it remembers as a lower bound.
- The platform's record for a printer that is not connected no longer counts as the printer
  reporting. A repeat of what the host last held must not make a machine that has been gone
  for hours look freshly quiet.

## 0.3.6 - 2026-12-11

### Fixed

- A message or a button press that arrives from a bot is ignored. Telegram marks every
  sender with is_bot and this module never looked at it, so an update claiming to come from
  the module's own bot was treated as a stranger at the door: the chat was told that
  "Hermes MK4 (@hermes_3dprinter_bot)" wanted into the farm, a join request was recorded
  under the bot's own id, and the bot answered itself. Nothing from a bot is recorded,
  answered or drawn now, and one log line names the sender if it happens again.

## 0.3.5 - 2026-12-11

### Fixed

- A command typed into a one-to-one chat is answered with a new message at the bottom of
  it, and the answer it replaces is removed. Every command used to edit one console message
  as old as the conversation, so /help was drawn three screens up, Telegram says nothing
  when a message changes, and the chat read as a module that had stopped. A group keeps the
  edit: its console is a board everybody reads in place.
- A button that asks for a screen belonging to the console, such as Farm on a card, is
  answered the same way. A press that lands on a printer's own message is still an edit of
  it, wherever it came from.

## 0.3.4 - 2026-12-11

### Fixed

- A message in a private chat that is not a command is answered with a message of its own,
  not only with an edit of the console. The console is still refreshed; the difference is
  that a message is the only thing Telegram tells a person about. Before this, typing a
  word at a live module showed nothing at all unless the person happened to be looking at
  the console, because an edit is silent and the farm it redrew was usually the farm
  already on screen.
- A group keeps the console refresh alone. No message is added to a chat carrying ordinary
  conversation, so a word there costs one edit of a message that already exists.

## 0.3.3 - 2026-12-11

### Fixed

- What a printer says in a dialog is folded onto one line and cut to a stated length
  where it is read, for all four fields a device reports: the code, each button label,
  the heading and the body. Before, the heading and the body were folded only where they
  were drawn and nothing was capped at all, so a machine that sent its dialog across
  several lines, or a paragraph where a sentence belongs, could open a gap in a card,
  break a key, or put a kilobyte into a message and into a log line. The ceilings are 32
  characters for the code, 64 for a button label, 100 for the heading and 200 for the
  body, each ending in an ellipsis where it was cut.
- The same four fields arriving on the platform's event frame are bounded the same way,
  so the notification about a printer and that printer's card cannot disagree about how
  long its machine is allowed to be.
- A dialog whose button label runs past 64 characters is shown trimmed. The answer is
  sent with the label the machine published, so such a label would be refused rather
  than answered: no printer this module has met comes near it, and the failure is a
  sentence in the chat rather than a button that does nothing.

## 0.3.2 - 2026-12-11

### Fixed

- A message in the chat that is not a command is answered with the fleet. Somebody on the list who
  types a stray word now has the farm drawn into the console instead of hearing nothing at all, which
  read as a module that had stopped. It is an edit of the console, not a new message, and a word with
  nothing changed behind it costs no edit.
- The console carries the line about a printer while it is showing one. While the console sits on the
  fleet or the alerts screen, a print that starts, a print that ends or a machine needing a person is
  written above it as well as above that printer's card, from the same memory: before this the two
  messages could disagree for the five minutes a line lives, and the message being read was the one
  that said nothing.

## 0.3.1 - 2026-12-11

### Fixed

- Asking for a printer's card posts a fresh one, and removes the one it replaces. Pressing
  a printer from the fleet, and every other path that opens a card, now answers with a new
  message instead of editing the old. Telegram sends a bot no event when somebody clears
  their chat history, and an edit to a hidden message still answers success, so before this
  a cleared chat looked like a module that had stopped working and only a restart helped.
  Now the press is the recovery.
- Every message the module posts for a printer is pinned, including one posted because the
  message it replaced no longer existed.
- A card for a printer that has left the farm is still drawn in the message it was pressed
  in, because there is no such printer to post a card for.

## 0.3.0 - 2026-12-10

### Changed

- **Telegram no longer notifies for print events.** Everything about a printer is now an edit of a
  message the chat already holds, and Telegram does not notify for an edit. A print that starts, a
  print that ends and a machine that needs a person are a line inside that printer's message: it is
  there when somebody looks, and it arrives silently. That is the trade, taken deliberately — the
  message is current all the time instead of arriving once, and a phone no longer buzzes for the
  farm. Only a message from a person rings it now.
- A chat holds **one console message**. Every command, and every button that is not about one
  printer — the menu, the fleet, the prints that ended, the alerts, the people, the help — is
  answered by editing it. Nothing posts a screen and then deletes the old one, so the history stops
  growing on its own.
- Each printer gets **a message of its own**, posted the first time the chat is shown that printer
  and edited from then on: the state word the printer published, what it is doing, the print, the
  temperatures, the z height and the keys its state accepts at that moment. It is pinned once, when
  it is posted, so the cards stay at the top of the chat. The console is not pinned.
- What happened to a printer is a **line held above its card for five minutes** and then dropped by
  the next paint, with no restart: `▶ Hermes MK4 started`, `✔ Hermes MK4 finished · 3h 11m`,
  `⚠ Hermes MK4 needs you · the steel sheet isn't on the bed (13109) · Retry / Ignore / Abort`,
  `… Hermes MK4 is not reporting · last heard 12m ago`.
- **A press is answered where it was pressed.** A confirmation under a printer's card, and the
  sentence the verb it confirms earns, both stay in that printer's message. A command typed in the
  chat is answered in the console. Neither writes into the other.
- The store is **schema version 5**. The upgrade drops the outbox rows a version 4 document holds —
  a row written by 0.2.x names no printer, so there is no message to put it in — and changes
  nothing else: chats, people, screens, what was announced, the requests, the confirmations, the
  mutes, the volumes, the memory, the offsets and the cursor come through as written. A line
  written down by 0.2.x and not yet delivered is lost at the upgrade rather than arriving after it.

### Fixed

- A card that is open now follows the machine. It is repainted when that printer's reading moves, or
  when the platform publishes an event about it, at most once every five seconds for one message,
  and it is not touched at all when the text and the keys would come out identical. A card left open
  through a print used to freeze at the numbers it was opened with.
- A printer's message somebody deleted is posted once more and the new id is remembered, instead of
  the module spending the rest of the print editing a message that is no longer there.
- A chat where the bot may not manage pinned messages still gets its cards: the refusal is one line
  in the log, and the card is drawn anyway.
- The fleet and the alerts screen, which are made of a reading, are repainted while somebody is
  looking at them; a console on any other screen is left alone until the next command, and a
  printer's change never rewrites it.

## 0.2.14 - 2026-12-10

### Fixed

- A pause, resume or stop the printer has not acted on is now described by the state word the
  printer is reporting, not by this module's doubt: `Resume sent · the printer still says PAUSED`,
  and `Stop sent · the printer still says PRINTING. The print on the bed is lost.` A printer that
  published no state word is said to have published none, and no word is invented for it.
- The wait after a verb is five seconds rather than about one, so a printer that takes a moment to
  write the state is seen instead of being declared silent. It still runs on the send queue and
  still settles on the first read that shows a different word.
- A command that has not landed stays visible on the card: `waiting for Hermes MK4 to stop…` sits
  under the header while the printer still reports the word the verb was sent from, and goes as
  soon as the word changes. It expires after five minutes, and a restart forgets it rather than
  drawing a wait a new process cannot know about.

### Added

- A `Reset` key on a printer's card, for a firmware that has stopped listening. It is offered only
  when the printer says `PRINTING`, its job carries a progress and a printed time, that printed
  time has not moved across two readings at least a minute apart, and the nozzle target is zero or
  unknown. It is an admin's key, takes the same `operate` grant as every other verb, asks before it
  acts — naming the printer and that the print on the bed is lost — and sends
  `core.command.reset_printer` with no arguments. A printer that no longer looks stuck when the
  confirmation is pressed is refused, and nothing is sent.

## 0.2.13 - 2026-12-10

### Fixed

- The board and a printer's card no longer go quiet on a machine that is standing in the middle of
  something. During a filament change the printer publishes `BUSY`, a hot nozzle and nothing else: no
  job state, no file, no progress, and nothing in the tree says whether it is changing filament,
  heating, levelling the mesh or calibrating. Every line now opens with the state word the printer
  published — `BUSY`, `ATTENTION`, `PRINTING`, or `unknown` when it published none — and behind it only
  what was measured: temperatures against their targets, `no filament loaded`, and `changing filament`
  when the module itself sent that printer a change in the last fifteen minutes.
- The print a machine was standing between is still on the line. The module remembers the last print
  each printer was seen running — file, percent, time printed, when it was seen — in its own store, so
  the row survives a restart, and draws it as `last print FILE at N%, seen 2m ago` for half an hour.
  Nothing in those words reads as printing.
- A line is held to 120 characters by dropping detail from the end. The state word is never dropped.

### Changed

- The store is schema version 4. The upgrade adds an empty memory and keeps every chat, person, screen,
  announced print, undelivered notification, offset and cursor as it was written.

## 0.2.12 - 2026-12-10

### Changed

- The confirmation that precedes answering a printer's dialog is two buttons on one row:
  "Confirm" followed by the machine's own label, and "Cancel". It used to draw three —
  Confirm and the bare label side by side, both sending the same answer, with Cancel
  underneath — so a printer offering Abort put "Abort" next to "Confirm", which reads as
  aborting the print rather than as the button that sends Abort.

## 0.2.11 - 2026-12-10

### Fixed

- A second fault inside ten minutes is announced. The "needs you" repeat window was keyed
  on the printer, so a farm that cleared a filament mismatch and then lost its steel sheet
  was told about the first and not the second. The window is keyed on the question now: a
  fault the printer has just raised is news whatever it raised a moment ago, and the same
  fault repeated inside the window is still one message.

## 0.2.10 - 2026-12-10

### Fixed

- Answering a dialog from Telegram now reaches the printer. The dialog's id is a number
  on the wire and a command takes it as an integer; this build read it as text, got
  nothing, and sent an empty id, which the host refused as an argument it could not read.
  At the printer that was a button that did nothing. The id is now read as the token the
  printer published, and a question that arrived without one is refused in words instead
  of being sent to fail.

## 0.2.9 - 2026-12-10

### Fixed

- A print that ends with no outcome is not announced at all. It is not reworded: the
  message is gone, with a dialog up or without one. On this farm those frames are usually
  not ends — Prusa Connect writes a fresh job row every time the printer's job pointer
  flaps, and ten rows were seen for one printer in a day, six of them the same five-hour
  file alternating with an eight-minute one, every row idle with no start and no end time.
  Each one used to earn a line saying a print had ended without saying how, naming
  whichever file the pointer happened to hold, seconds after the message that already said
  what the printer wanted. Nothing is recorded in the chat for them now; the file is still
  remembered, so the start that follows an interrupted print still reads `▲ resumed`.
- A print is announced as started once. A start naming the file the printer is already
  reported as running is the same print still going and is not announced again, and a
  start naming a different file within two minutes of an announced start is the pointer
  flapping rather than a second print. A print that really ends — finished, failed or
  cancelled — frees the printer, so the next start is announced however soon it comes.
  Both are logged in one line naming the printer and the file, so a silence has a reason
  in the log even when the chat has none.
- The needs-you message carries the machine's own buttons again. The event that raises it
  often carries the dialog's code and no button list at all, so the message arrived with
  `Card` and `Mute this printer` and no way to answer the machine. The buttons are read
  from this module's own reading of the printer's state tree — the same reading the card
  draws and a press answers against — and they come out in the machine's order, three to a
  row, with the same payloads a press already understood.

## 0.2.8 - 2026-12-10

### Fixed

- One attention cycle is one message again. When a printer stops mid-print to ask
  something, the platform ends the row it was running and opens a new one when the print
  carries on, and it records the outcome of that interrupted row as "nobody said how it
  ended". Announced as it arrived, one sheet warning read as `needs you`, then `the print
  ended and the printer did not say how` at 0 percent, then `started` again — three
  messages for one interruption, and the middle one alarming. A print that ends with no
  outcome is now left unannounced while that printer has a dialog up: the message with the
  buttons on it is the news.
- The start that follows reads `▲ Hermes MK4 · resumed · dragon.gcode` rather than
  `started` when it is the same printer and the same file within fifteen minutes of that
  interrupted row, because the print never stopped. A different file, or a start more than
  fifteen minutes later, is a plain start, and a restart forgets the interruption: a
  process that did not see it happen says nothing about it.
- A print that ends with no outcome and no dialog up says what is known in plainer words —
  `the print ended and the printer did not say how` — with the last progress after it.

### Added

- The notification that says a printer needs you carries the machine's own buttons, in the
  machine's order, so the question can be answered from the phone. They are read from the
  dialog every time: the sheet question brings Retry, Ignore and Abort and the filament
  question brings Change, Ok and Abort because the firmware sends them, not because this
  module has a table of them. A dialog with more than three buttons is laid out three to a
  row.
- Pressing one of them answers the machine in two steps. The first press draws the label,
  the printer and what the fault table says is wrong — `Ignore on Hermes MK4?` / `The
  printer is saying the steel sheet isn't on the bed (13109).` — with `Confirm` and the
  button's own label to send it, and `Cancel` to put the question back. The second press
  re-reads the dialog and sends the machine's own `core.command.dialog_action` with the
  button and the dialog id; a question that has changed, or one that is gone, is refused
  and nothing is sent.
- Answering a dialog is an administrator's action and takes the same operate grant as
  pause, resume and stop: without it the message names the grant an administrator has to
  write, exactly as the printer's card does.

### Changed

- A waiting join request's Deny button carries `ny` where it carried `dn`, because a
  dialog's Cancel is `dn` and one payload cannot mean two things. A refusal prompt drawn by
  0.2.7 and pressed after this upgrade is not one this release knows; the request itself
  expires within a day, and the next request draws a fresh prompt.

## 0.2.7 - 2026-12-10

### Added

- A printer that stops to ask something now says what it is asking. The machine sends a
  five-digit code — more often than not with no words at all — and this module turns it
  into a sentence: `Hermes MK4 — needs you · the steel sheet isn't on the bed (13109) ·
  Retry / Ignore / Abort`. Twenty-three faults a farm meets are named in this module's own
  words, on the board, on the printer's card, on the alerts screen and in the notification.
  A code nobody has written down yet is carried through with the page Prusa publishes for
  it, which is the same one the printer's own QR code opens.
- Where a firmware describes its own dialog, that description is shown instead of the
  table's, because the machine is describing the fault it is actually in.

## 0.2.6 - 2026-12-08

### Fixed

- When Telegram refuses to delete the screen a command replaces — it refuses anything
  older than 48 hours — that screen now loses its buttons instead of keeping them. A
  screen left in the chat is then history; it is no longer a second set of controls
  answering into a screen the chat does not hold.
- The replaced screen is removed only once the store holds the new message id. Removing it
  first could leave a chat whose saved screen was a message that no longer existed, which
  a restart would then try to repaint.

## 0.2.5 - 2026-12-08

### Fixed

- A command is answered where the person is looking. Every screen is an edit of the one
  message a chat holds, and that message was posted once and stayed where it was: a few
  days of announcements later, `/fleet`, `/jobs`, `/alerts`, `/people`, `/help` and the
  Card button all worked and changed a message far above the conversation, so nothing
  appeared. A command now posts a fresh screen and removes the one it replaces; a button
  pressed on the current screen still edits it in place.

## 0.2.4 - 2026-12-03

### Fixed

- Removing a person now stops what they receive, not only what they can do. Their
  private chat stops being a place this bot speaks in, the board it holds stops being
  rewritten, and any notification waiting for them is dropped. An install that removed
  somebody under an earlier release clears those on the next start, and says so in one
  log line.
- A store that could not be written no longer puts the module's data directory path in
  the chat. The message says the change could not be saved and to try again; the path
  and the reason go to the log.

## 0.2.3 - 2026-12-02

### Fixed

- A chat becomes a place this bot speaks in only because an admin bound it. 0.2.2 also
  registered, at every start, any chat that held a saved screen — so a member who had
  pressed `/fleet` in a private chat started receiving every notification in the farm
  after a restart. That repair is gone: an admin sends one command in the chat that
  should be told, and nothing else can make it an audience.
- A failed read no longer quotes the server in the chat. `/jobs` and a printer's card say
  that the server could not answer, and the server's own words go to the log where an
  operator looks for them.
- `sends` now declares this module's own principal, which the card and `/help` print as
  part of the grant request they show when a printer cannot be controlled.

## 0.2.2 - 2026-12-02

### Changed

- The module's own store is now schema version 3; it holds the notifications that have
  not been delivered yet. The upgrade happens by itself the first time 0.2.2 starts: the
  allowlist, the chats, the board each chat holds, the pending join requests, the stop
  confirmations, the alert volumes, the mutes and the offsets all come through unchanged.
  An older release refuses a version 3 document instead of reading it wrongly, so a
  downgrade is a refusal and not a lost allowlist.
- `GET /status` counts `notifications.failed` beside `sent` and `skipped`: how many
  messages Telegram or the queue refused since this start, every one of which is still
  written down and waiting.

### Fixed

- A notification that Telegram has not accepted survives a restart. A print that ends
  while the bot is rate-limited, or while the module is being restarted, is written down
  in the module's store before it is queued, and the next start sends it again. Anything
  up to six hours old is replayed; older messages are dropped with one line in the log
  saying how many. Before this a message that never left was lost for ever, because the
  store already recorded that print as announced.
- The log says what actually happened. `queued for chat …` means the message is waiting,
  `delivered to chat …` means Telegram has taken it, and `could not deliver to chat …`
  carries the reason it has not. On 2026-12-02 a finished print was logged as sent at
  15:15 and never arrived, because the queue answering was reported as the send.

## 0.2.1 - 2026-12-02

### Changed

- The board repaints at most once every ten seconds, and when Telegram names a wait the
  whole queue holds until it has passed instead of one job sleeping inside it. Under load
  the bot earned `429 too many requests: retry after 4544` and then sent nothing for
  seventy-six minutes, a print finishing included.
- `[Pause]` and `[Resume]` ask first, in place: the card offers `[Pause it]` / `[Keep
  printing]`, or `[Resume it]` / `[Leave it paused]`, and nothing moves until one of them
  is pressed. The confirmation is good for sixty seconds and for the print it was drawn
  against, and it is the decision of the person who asked: a press from anybody else in
  the group is refused and sends nothing.
- `GET /status`, `GET /people` and `GET /chats` answer only a caller the server says may
  configure this module. An allowlist of Telegram ids, names and usernames is who has
  been let into a farm and who is waiting at the door, so it is guarded like the writes
  that change it: anybody else is refused with `DENIED` and reads nothing.
- A chat becomes one this bot speaks in only when an admin types a command in it or
  presses one of its buttons. A member's command is answered as before, and no longer
  makes their own chat an audience for every notification.
- The line a person waiting to be let in reads, when no administrator can be reached
  privately, names no administrator. Which one it was, and the reason, is in the log.

### Fixed

- A message this bot puts in a chat no longer carries the server's or the host's own
  error text. `The printer's record could not be read, so nothing was sent.` is what a
  person reads; the fault itself is in the log.

## 0.2.0 - 2026-11-28

### Added

- The bot answers in a group chat with the staff. `/start` is the menu: `[Fleet]`,
  `[Jobs]`, `[Alerts]`, `[People]`, `[Help]`.
- `/fleet` lists every printer on one line each — state, percent, time left, or
  `not reporting` and how long — with each printer's name as a button.
- A printer's card shows its state, file, material, progress, time left,
  temperatures and z, and offers `[Pause]` while it is printing, `[Resume]` while it
  is paused, `[Stop]`, and `[⟳ Refresh]`. Every screen edits the same message.
- `[Stop]` asks first, in place, naming how far the print has got, how long is left
  and what is loaded. The confirmation is good for sixty seconds and for the print it
  was drawn against.
- Notifications, as separate messages: a print starting, a print ending (finished,
  failed, cancelled, or `I don't know how it ended`), and a printer that needs a
  person. Each carries `[Card]` and `[Mute this printer]`.
- `/jobs` lists the last ten prints that ended. `/people` shows who is waiting and who
  is in, and lets an admin admit, refuse or remove.
- `/alerts` opens with what needs a person now, across the whole farm: the printers with
  a dialog up (with the machine's own wording for it), then the printers nothing is
  being heard from and for how long. `departed` is a printer switched off, so it is
  never listed as needing a person. Each printer under the first group carries
  `[Mute this printer]`, and a muted one says so and offers `[Unmute …]`. The screen
  repaints itself when a printer starts waiting or stops reporting.
- `/alerts` sets this chat's volume to everything, errors only or off, under the live
  section.
- A person is named by Telegram's own profile: their first and last name, their
  `@username`, and their role at the end. The profile is learned from their next
  message or button press, and asked for directly with `getChat` when the store has
  never held one.
- The door: a stranger's message or `/start` becomes a join request, and every admin
  gets a private prompt with `[Let in]` and `[Deny]`.
- The settings `admin_user_id` names the first admin. It is written into the module's
  own store at the first start and is not read again.
- The manifest asks for `operate`, because the card sends `pause_print`,
  `resume_print` and `stop_print`.
- `GET`/`POST /people`, `DELETE /people/{id}`, `GET`/`POST /chats` and
  `DELETE /chats/{id}`: the operator's own way in, for a script that would rather
  paste a user id than press a button.

### Changed

- The first admin is written into the store with their numeric id and role and no
  name, and a document that still says `the first admin` is repaired on the next start.
  A name this module invented is worse than the id, which is a fact: the screen shows
  the id until Telegram says what the person is called.
- The bot's state moved into one document with schema version 2. A version 1
  document is upgraded on the first start: its chats are kept, and the one-time
  pairing code is dropped because the door is now an admin's approval.
- `GET /status` answers what the bot is doing — who is allowed, who is waiting, each
  chat's volume, and how much of both the telemetry and the durable event stream has
  been read.

### Removed

- `POST /pairing`, and the pairing code that bound the first chat. A stranger can no
  longer let themselves in with a code read out of a log: an admin answers.
- The `message` setting, and `GET /telegram-printer-farm`: the scaffold's one line,
  replaced by the routes above.
