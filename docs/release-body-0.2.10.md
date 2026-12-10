# Telegram printer farm 0.2.10

One line of the answer was wrong, and it made every button look broken.

## Upgrading

Install 0.2.10 over 0.2.9. Nothing to re-enter.

## What was wrong

The message telling you the printer is waiting carried the machine's own buttons, the
confirmation drew correctly, and the second press built the right command — with one
fault: the dialog's id.

A dialog id is a number. `/dialog/id` reads `472729298`, the command that answers a dialog
takes it as an integer, and this build read that path as text — which a number is not. So
the value came out empty, the command carried an empty id, and the host refused the whole
thing:

    the command does not accept that argument: ARGUMENT_MALFORMED: argument not readable
    as its kind

At the printer, one button press did nothing at all. Every other part of the answer was
correct, which is why it looked like the buttons were the problem.

## What changed

The id is read as the token the printer published rather than as text: a string loses its
quotes, a number keeps its digits. And a question that arrived with no id at all is no
longer offered — it is refused in words, because the command cannot be built without it.

## What it sends to Telegram

Unchanged.
