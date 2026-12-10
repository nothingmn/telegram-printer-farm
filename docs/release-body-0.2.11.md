# Telegram printer farm 0.2.11

One fix: a second fault used to go unannounced.

## Upgrading

Install 0.2.11 over 0.2.10. Nothing to re-enter.

## What was wrong

A printer that keeps asking is one message every ten minutes, not sixty, so the module
remembers when it last spoke about each printer. That memory was keyed on the printer
alone, and it swallowed everything else: clear a filament mismatch, lose the steel sheet
two minutes later, and the second question produced nothing at all — the printer was still
inside the window it had opened for the first.

The board kept up the whole time; it was the message that went quiet.

## What changed

The window is keyed on the question rather than the printer. A fault the printer has just
raised is news whatever it raised a moment ago, so a different code is announced
immediately, and the same code repeated inside ten minutes is still one message.

## What it sends to Telegram

Unchanged.
