# Telegram printer farm 0.3.1

A cleared chat is recoverable by asking, instead of by restarting.

## Upgrading

Install 0.3.1 over 0.3.0. Nothing to re-enter.

## What changed

Telegram sends a bot no event when a person clears their chat history, and an edit to a
message they have hidden still answers success. The module therefore could not tell that
its card had become invisible: it kept editing a message nobody could see, kept its id, and
looked broken. Only a restart helped, and even that changed nothing until the message was
finally refused.

Asking for a card now posts a fresh one. Press a printer in `/fleet` and its card arrives,
whatever became of the last one; the message it replaces is deleted if Telegram still has
it, and the new one is pinned. The same is true of every path that opens a card.

A card for a printer that has left the farm is still answered in the message it was pressed
in: there is no such printer to post a card for, and inventing one would put a message in
the chat about a machine that no longer exists.

## What it sends to Telegram

Unchanged. The module now deletes its own previous message when it posts a card.
