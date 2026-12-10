# Telegram printer farm 0.2.8

A printer that stops to ask something can be answered from the group, and one interruption
is one message instead of three.

## Upgrading

Install 0.2.8 over 0.2.7. Nothing to re-enter.

Two things worth knowing before you do:

- Answering a dialog takes the operate grant, exactly as pause, resume and stop do. A
  printer this module may read and not control still shows the buttons, and the answer is
  refused with the line that names the grant, as the printer's card is.
- A waiting join request's Deny button is drawn with a new payload. One drawn by 0.2.7 and
  pressed after this upgrade answers "that button is not one this release knows": the
  request expires within a day, and the next one draws a fresh prompt.

## What was wrong

When the printer dropped into ATTENTION mid-print, Prusa Connect ended the job row it was
running — with the outcome `unknown`, because nobody told it how that row ended — and
opened a new one when the print carried on. This module announced all three:

    ⚠ Hermes MK4 needs you · the steel sheet isn't on the bed (13109) · Retry / Ignore / Abort
    ? Hermes MK4 · dragon.gcode · I don't know how it ended — the printer said nothing · 0% done
    ▶ Hermes MK4 started · dragon.gcode

The middle line is the host's bookkeeping. From a phone it reads as a print that failed at
0 percent, and it arrived seconds after the message that already said what the printer
wanted.

And the buttons in the first line were only words in a sentence. The machine offers buttons
it will accept; the chat showed what they were called and gave nobody a way to press them.

## What it says now

An interrupted print is one message, and the message carries the machine's own buttons:

    ⚠ Hermes MK4 needs you · the steel sheet isn't on the bed (13109) · Retry / Ignore / Abort
    [ Retry ] [ Ignore ] [ Abort ]
    [ Card ] [ Mute this printer ]

Press Ignore and that same message becomes:

    Ignore on Hermes MK4?

    The printer is saying the steel sheet isn't on the bed (13109).

    Nothing is sent until Confirm is pressed.
    [ Confirm ] [ Ignore ]
    [ Cancel ]

Confirm sends the printer its own `core.command.dialog_action`, carrying the button and the
id of the dialog the printer is showing, and the message reads:

    Ignore sent to Hermes MK4.

    The card shows what the printer does next.

When the print carries on after the question is answered, the start says so:

    ▲ Hermes MK4 · resumed · dragon.gcode

Details worth knowing:

- The buttons are read from the dialog every time, never from a table of codes. The sheet
  question brings Retry, Ignore and Abort and the filament question brings Change, Ok and
  Abort because the firmware sends them. A dialog with more than three buttons is laid out
  three to a row, and the label travels to the printer by its place in the list, so a long
  label costs the button nothing.
- The sentence under the confirmation comes from the fault table, and a code the table does
  not carry is said to be one this build has no sentence for rather than guessed at.
- Every press is answered against the printer as it is now. A question that has been
  answered on the machine, or replaced by another, is refused and nothing is sent; a
  confirmation whose label is no longer the one it was drawn for says the question changed
  and puts the live buttons back. Cancel does the same thing deliberately.
- Fifteen minutes, the same file, and no restart in between: past any of those a start is a
  start. A print that ends with no outcome and no dialog up still says so — `the print ended
  and the printer did not say how` — with the last progress after it.

## What it sends to Telegram

The same list as before, so nothing new leaves this module for Telegram: printer names and
ids, states, progress, the file, the material, temperatures, z height, the attention code
with the machine's buttons or its own wording, the outcome, printed time, filament, this
module's principal, and the ids, names and usernames of the people admitted or waiting, with
a Prusa help link for a code this build does not recognise. What is new is how the buttons
travel: as buttons, in the machine's order, instead of as a list in the sentence. The two
values that answer a dialog — the button and the dialog id — go to the printer and never to
Telegram.
