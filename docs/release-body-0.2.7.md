# Telegram printer farm 0.2.7

A printer that stops to ask something now says what it is asking.

## Upgrading

Install 0.2.7 over 0.2.6. Nothing to re-enter.

## What was wrong

When a printer stops mid-print to ask a question — the steel sheet is not on the bed, the
filament does not match the G-code, a crash needs a decision — the machine puts a dialog on
its own screen. An MK4 sends that dialog as a five-digit code and the buttons it offers,
and no words at all. Prusa Connect turns it into one issue, "waiting for an operator", and
this module said exactly that:

    Hermes MK4 — a dialog is waiting on the machine

True, and useless from a phone. The number that says *which* problem was being received and
thrown away.

## What it says now

    Hermes MK4 — needs you · the steel sheet isn't on the bed (13109) · Retry / Ignore / Abort

The code is the printer's own, so it can be quoted to support or typed into Prusa's lookup.
The sentence is this module's description of the fault, written for somebody holding a
phone. Twenty-three faults are named: the steel sheet, stuck or unloaded or wrong filament,
bed and hotend heating, thermal runaway, Z homing, crash recovery, the print fan, heaters
timing out, steppers switching off, an unfinished self-test, an incompatible G-code, a file
error, a power cut, and a printer that cannot register with Prusa Connect.

The same sentence appears on the farm board, on the printer's card, on the alerts screen,
and in the notification when the printer starts waiting.

Two details worth knowing:

- If the firmware describes the dialog itself, that description is shown instead. It is
  more specific than any table — it may name the spool and both materials — and the machine
  is describing the fault it is actually in. The code follows it in brackets.
- A code this build has no sentence for is not guessed at. It is carried through with the
  page Prusa publishes for it, `help.prusa3d.com/en/<code>`, which is the same address the
  printer's own QR code opens.

## What it sends to Telegram

The attention code, the dialog's buttons or wording, and — only for a code this build does
not recognise — a link to Prusa's article for it. Everything the module sent before is
unchanged.
