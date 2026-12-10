# Telegram printer farm 0.2.9

A print is announced once, a printer's job pointer flapping is silence, and the message
that says a printer needs you has the machine's buttons on it again.

## Upgrading

Install 0.2.9 over 0.2.8. Nothing to re-enter.

One thing worth knowing before you do: a print that ends with no outcome is no longer
announced at all. If you relied on that line to notice a print that stopped when the module
was restarting, the card still shows what the printer is doing, and the job history on the
Prusa Connect page is unchanged.

## What was wrong

Two things, and both were visible on one printer in one day.

**A stream of lines about prints that had not ended.** Prusa Connect writes a new job row
every time the printer's job pointer flaps. Ten rows existed for this printer, six of them
the same five-hour file alternating with an eight-minute one, every one of them idle with
no start time, no end time and no outcome. Each row earned a message:

    ? Hermes MK4 · dragon.gcode · the print ended and the printer did not say how
    ? Hermes MK4 · owl.gcode · the print ended and the printer did not say how
    ▶ Hermes MK4 started · dragon.gcode
    ? Hermes MK4 · dragon.gcode · the print ended and the printer did not say how

None of that was news. It was the host bookkeeping which file its pointer last held, and
from a phone it read as a print failing over and over at 0 percent.

**A needs-you message with no buttons.** The message arrived with the dialog's code and
with `Card` and `Mute this printer` under it, and no machine keys at all: the event the
host publishes carries the code without the dialog's button list. The buttons were in the
printer's state tree the whole time, which is where the press handler was already reading
them from.

## What it says now

An interrupted print is still one message, and it can still be answered from the group:

    ⚠ Hermes MK4 needs you · the steel sheet isn't on the bed (13109) · Retry / Ignore / Abort
    [ Retry ] [ Ignore ] [ Abort ]
    [ Card ] [ Mute this printer ]

Nothing follows it. When the print carries on:

    ▲ Hermes MK4 · resumed · dragon.gcode

And when a print really ends:

    ✔ Hermes MK4 finished · dragon.gcode · 5h 37m · about 271 g

Details worth knowing:

- An end with no outcome is announced nowhere, with a dialog up or without one. The
  sentence that used to explain it is gone with the message rather than reworded.
- A start is announced once. A start naming the file the printer is already reported as
  running is the same print still going; a start naming a different file within two
  minutes of an announced start is the pointer moving, not a second print. Both are one
  line in the module's log saying which printer, which file, and why nothing was sent.
- A print that really ends — finished, failed or cancelled — frees the printer, so the
  next start is announced however soon it comes. A person who re-slices a file and starts
  it again a minute later sees a new print, because that is what it is.
- The buttons are the machine's own, in the machine's order, read from the event when it
  carries them and from this module's own reading of the printer's state tree when it does
  not. A dialog with more than three buttons is laid out three to a row, and a long label
  still costs the button nothing because the label never travels in the payload.
- A printer this module has no reading of yet keeps the two keys it always had: `Card`
  and `Mute this printer`. Nothing is invented for a machine that has not been seen.

## What it sends to Telegram

The same list as 0.2.8, so nothing new leaves this module for Telegram: printer names and
ids, states, progress, time left, the file, the material, temperatures, z height, the
attention code with the machine's buttons or its own wording, how a print ended, printed
time, filament, this module's principal, and the ids, names and usernames of the people
admitted or waiting, with a Prusa help link for a code this build does not recognise. One
thing stops travelling: the line for a print that ended with no outcome. The buttons were
already declared as "buttons or wording", and the two values that answer a dialog — the
button and the dialog id — still go to the printer and never to Telegram.
