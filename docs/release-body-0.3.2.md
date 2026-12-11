Telegram Printer Farm 0.3.2 — the chat answers a stray word, and the console carries the news

Two fixes, both about the message being read.

**A message that is not a command is answered with the fleet.** Typing a stray word at the bot used to
produce nothing at all, which is indistinguishable from a module that has stopped. Somebody on the list
now has the farm drawn into the console instead — the same screen `/fleet` draws, as an edit of the
message the chat already holds, so a group carrying ordinary conversation collects no extra message for
it. A word with nothing changed behind it costs no edit.

**The console carries the line about a printer while it is showing one.** The line a print earns —
started, finished, failed, needs you — lived only above that printer's own message. While the console
sits on the fleet or the alerts screen it shows the same machines, so it now carries their lines too,
read from the same memory: the two messages can no longer disagree for the five minutes a line lives,
and the message being read is the one that says something.

Everything else is 0.3.1. No new setting, no new route, no new permission. Notifications are still
lines inside a message and never messages of their own, so a print still does not buzz a phone.

The message model is in `docs/messages.md`; what the module does and how it was proved is in
`docs/handoff.md`.
