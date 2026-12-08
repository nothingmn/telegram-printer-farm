# Telegram printer farm 0.2.5

One fix: the screens come back where you are looking.

## Upgrading

Install 0.2.5 over 0.2.4. Nothing to re-enter — allowlist, bound chats, alert volumes,
pending requests, the message each chat holds and every printer's granted control are all
kept. The first command you type after upgrading posts its screen as a new message.

## What was wrong

Every screen this module draws is an edit of one message per chat. That is what keeps a
farm's chat readable: a printer's card updates in place instead of a new message on every
reading, and the history stays a log of what was announced.

The message is posted once, when the first screen is drawn, and then it stays where it was
posted. A few days of notifications later it is far above the conversation. A typed
command still edited it — the work was done, the screen was redrawn, no error anywhere —
but the person was looking at the bottom of the chat and saw nothing. Only the button's
acknowledgement appeared, which made six working commands look like six broken ones.

## What changed

A command is answered with a new message, posted under what the person just typed, and the
screen it replaces is removed from the chat, so the chat still holds one screen with the
announcements around it.

A button pressed on the screen you are already looking at still edits it in place: that is
the case where editing is the right answer, because you are looking at the message being
changed. A button on an older screen that has since been replaced gets the same treatment
as a command, so it answers where you pressed it.

## What it sends to Telegram

Unchanged. The module now also deletes the screen it replaces, which is its own message,
and sends no data with that call beyond the chat and message id.
