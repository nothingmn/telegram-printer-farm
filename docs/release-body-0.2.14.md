# Telegram printer farm 0.2.14

The printer's word, not ours.

## Upgrading

Install 0.2.14 over 0.2.13. Nothing to re-enter, and the module's own file does not change: the wait
a card carries and the two readings a wedged printer is judged on live in the process. A restart
forgets them, which is the point — a new process does not know what the last one sent, so it says
nothing about it rather than drawing a wait it cannot stand behind.

## What changed

A stop was pressed from Telegram and the host took it. The printer went on saying `PRINTING` for
minutes: the job at nought percent, the printed time frozen at eighty-nine seconds, the nozzle
cooling to a target of zero and the z axis where it had stopped. The card said "Stop was sent, but
the printer has not confirmed it yet", which reads as this module being unsure of its own act. The
uncertainty was the printer's. Three things changed because of that.

**The card names the word the printer is reporting.** An accepted pause, resume or stop that has not
moved the machine now reads `Resume sent · the printer still says PAUSED`, or `Stop sent · the
printer still says PRINTING. The print on the bed is lost.` — the cost stays in the sentence,
because it is paid whether or not the machine has noticed. A printer that published no state word at
all is said to have published none; no word is invented for it.

**The wait is five seconds, not one.** A machine writes the state and publishes it a moment after it
takes a verb, and a second was long enough to catch a pause and too short to tell a stop from a
printer that was thinking about it. The wait still runs on the send queue, one read every half
second, and it still stops on the first read that shows a different word, so an ordinary pause is
drawn as quickly as it ever was.

**A command that has not landed stays on the card.** While the printer still reports the word the
verb was sent from, the card carries one line: `waiting for Hermes MK4 to stop…`. It goes the
moment the printer reports any other word, and it goes after five minutes whatever the printer says,
so a card cannot carry last night's wait.

**A `Reset` key, for a firmware that has stopped listening.** The platform advertises
`core.command.reset_printer` and this module never offered it. It is the way out of the machine above
— a printer that claims to be printing while nothing about the print moves — and it is offered only
when all of this is true: the printer's own word is `PRINTING`, its job carries a progress and a
printed time, that printed time has not moved across two readings at least a minute apart, and the
nozzle target is zero or unknown. A print that is making progress never sees the key, and neither
does a paused printer. It is an admin's key, it takes the same `operate` grant as Pause, Resume and
Stop, and it asks first, naming the printer and the print on the bed. A machine that no longer looks
stuck when the confirmation is pressed is refused and nothing is sent.

## What it sends to Telegram

The same kinds of fact as before. What is new is that an answer quotes the state word the card was
already drawing in its header, and one line names a command that is waiting — the printer's name and
a verb this module sent. A reset sends the verb and no arguments, and nothing about the printer
travels with it that a pause did not already carry. No new field leaves the module.
