# Telegram printer farm 0.2.6

Two small fixes in how a command's screen replaces the one before it, both asked for in
the review that approved 0.2.5.

## Upgrading

Install 0.2.6 over 0.2.5. Nothing to re-enter.

## What changed

**A screen that cannot be deleted loses its buttons.** Telegram refuses to delete a
message older than 48 hours. When that happens the old screen stays in the chat, which is
harmless as history and not harmless as a control: its buttons still answer, and pressing
one redraws into the screen the chat holds now, so a stale button appears to do nothing or
to do something else. The old screen's buttons are now taken away when the delete is
refused, and its text stays behind as history.

**The old screen goes only after the new one is recorded.** The new message id is written
to the module's store first, and the replaced screen is removed only once that write has
succeeded. If the store cannot be written, the old screen stays: a chat whose saved screen
points at a message that no longer exists would repaint into nothing after a restart, which
is worse than one extra screen.

## What it sends to Telegram

Unchanged. Two calls carry ids only: the delete of the replaced screen and the removal of
its buttons; both name the chat and the message and nothing else.
