## 0.4.2 — the model, and six defects an independent review found in it

**One model, chosen and written down.** A chat is a board; a one-to-one chat is also a conversation. In your
private chat every event arrives as a message, so the phone tells you and the chat keeps a record. In a group
the console is edited in place and the news stays a line on the board.

- Started, finished, failed, cancelled, needs you, went away and came back are each a message in a one-to-one
  chat, and a line inside the printer's message in a group.
- A command in a one-to-one chat is answered where you are looking: the answer replaces the previous console.
- A printer needing a person repeats every 30 minutes for the first two hours, then hourly.
- A printer going away or coming back is mentioned at most once per printer per eight hours.

**Fixed since 0.4.0**

- A word that is not a command is answered once, not with an edit plus a copy.
- An answer posted at the bottom of your chat can no longer be overtaken by a repaint of the message it was
  replacing.
- The catch-up line after a lost event stream arrives in every chat.
- A message that could not be sent is replayed for six hours, like a line.
- The finished line no longer names an estimated mass: turning filament length into grams assumes a diameter
  and a density the module cannot see.
- A chat records whether it is a person or a group the first time it is spoken to.

Requires store schema 6, which upgrades in place: chats, people, views and the allowlist are kept.

A fifteen-minute test sheet from the phone is in the portfolio at
`docs/program/telegram-farm-test-sheet.md`.
