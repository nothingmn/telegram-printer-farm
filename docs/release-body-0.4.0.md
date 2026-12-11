## 0.4.0 — one model, written down

A chat is a board; a one-to-one chat is also a conversation. In your private chat every event now arrives as
a message, so the phone tells you and the chat keeps a record. In a group nothing changed: the console is
edited in place and the news is a line on the board.

- A print starting, finishing, failing, being cancelled, a printer needing you, a printer going away and a
  printer coming back are each a message of their own in a one-to-one chat.
- The same news stays a line inside the printer's message in a group.
- A command in a one-to-one chat is answered where you are looking: the answer replaces the previous console.
- A printer needing a person now repeats every 30 minutes for the first two hours and hourly after that,
  instead of every ten minutes for ever.
- A printer going away or coming back is mentioned at most once per printer per eight hours.

The model is written down in `docs/messages.md` and is what every future change is measured against.

Requires store schema 6, which upgrades in place: chats, people, views and the allowlist are kept.
