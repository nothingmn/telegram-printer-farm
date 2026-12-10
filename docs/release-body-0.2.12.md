# Telegram printer farm 0.2.12

One button shape fixed.

## Upgrading

Install 0.2.12 over 0.2.11. Nothing to re-enter.

## What changed

Asking you to confirm an answer to the printer's dialog drew three buttons: `Confirm` and
the machine's bare label side by side, both sending the same answer, with `Cancel`
underneath. With a printer offering Abort that read as `[Confirm] [Abort]` — which looks
like a choice between confirming and aborting the print, when both of them sent the answer.

It is now two: `[Confirm Abort] [Cancel]`. The label travels inside the button that sends
it, so there is one button per choice and no second key doing the same thing.

## What it sends to Telegram

Unchanged.
