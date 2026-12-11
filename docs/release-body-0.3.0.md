# Telegram printer farm 0.3.0

One console, one live message per printer, and the phone stays quiet.

## Upgrading

Install 0.3.0 over 0.2.14. The settings are unchanged: `bot_token`, `admin_user_id`, `farm_name`
and `read_every` mean what they meant, and nothing has to be re-entered.

The module's own file moves from schema version 4 to 5 in one step at the first start. What the
step does is small and worth knowing before you take it: the outbox rows a 0.2.x document holds are
emptied, because a row written by 0.2.x names no printer and there is nowhere to draw it now. So a
line that 0.2.x wrote down and never delivered is dropped at the upgrade rather than arriving
afterwards. Everything else — who may use the bot, the chats, the message ids, what was announced,
the join requests, the stop confirmations, the mutes, the volumes, the memory of what each printer
was printing, the long poll's place and the bus cursor — is read back exactly as it was written.

One consequence is visible in a chat. A chat in 0.2.x held one message, and if that message was
showing a printer's card then that is the id the upgrade finds recorded against that printer. So
that message becomes the printer's own card — correct, and where the person already was — and the
chat gains a console the next time somebody types a command. A printer whose card was carried over
this way is not pinned until its message is posted again, because the pin is one call made when the
message is created; nothing unpins it either, so a card that was already at the top stays there.

## What changed

**Every screen is now an edit.** The chat holds one console — the menu, the fleet, the prints that
ended, the alerts, the people, the help — and one message per printer, and every command and every
button is answered by rewriting one of them. 0.2.x posted a new screen and deleted the one it
replaced, so a chat's history grew on its own, and a screen older than two days could not be deleted
at all: its buttons stayed live under text that was no longer true. Neither case exists now. A
person's chat holds a console and a card per machine, and the scroll of yesterday's screens stops
being made.

**A printer's card lives in that printer's message.** It is posted the first time the chat is shown
that printer, pinned so the cards stay at the top, and edited for the rest of its life: the state
word the printer published, what it is doing, the print and its percent and time left, the
temperatures against their targets, the material, the z height, and the keys the printer's state
accepts at that moment. The console is not pinned, so the cards are the only thing competing for
the top of the chat.

**A card that is open follows the machine.** 0.2.x painted a screen from the handler that drew it,
so a card opened during a print froze at the numbers it was opened with and a card whose verb had
been sent still showed `[Pause]` after `[Resume]` had become the truth. Now the repainter watches
the readings and the platform's events, marks the message of the printer that moved, and repaints
it: at most once every five seconds for one message, and not at all when the text and the keys
would come out identical. The fleet and the alerts screen are repainted the same way while somebody
is looking at them; a console on any other screen is left alone until the next command.

**A print is a line, not a message — and it does not ring a phone.** A print that starts, one that
ends and a machine that needs a person are a line held above that printer's card for five minutes:

```
▶ Hermes MK4 started · milk-crate
Hermes MK4 — printing
milk-crate · PETG · 47% · 1h 12m left
nozzle 240/240 °C · bed 60/60 °C · z 12.4 mm
```

Telegram notifies for a message and not for an edit, so a line appearing above a card arrives in
silence. That is the trade you take with this release: the farm is always current and never
interrupts. A phone will still buzz for a person's message, a join request in your private chat,
and nothing else.

**A press is answered where it was pressed.** A confirmation under a printer's card, and the
sentence the verb it confirms earns, both land in that printer's message. A command typed in the
chat is answered in the console. Before this release a press could be answered in whichever message
the chat happened to hold.

## What it sends to Telegram

The same kinds of fact as before, in a different shape: printer names and ids, the state word, what
the machine is doing, progress, time left, the file, the material, the nozzle and bed temperatures
against their targets, the z height, the attention code with the machine's own button labels or this
module's sentence for it, the outcome of a print, how long it printed, the filament it used, this
module's principal, and the ids, names and usernames of admitted and waiting people. An unknown
attention code still adds the Prusa help link.

What stops is the message: a line that used to arrive as a message of its own now arrives as an
edit. Nothing new about a printer leaves the module, and the module still talks to one host outside
Connect — `api.telegram.org:443`, outbound, with no webhook and no listening port.
