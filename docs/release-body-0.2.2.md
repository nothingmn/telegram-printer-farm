# Telegram printer farm 0.2.2

A patch release, and the one to install if a finished print has ever gone unsaid. The
farm board, the printer cards, the notifications and the settings are the ones you
already have; what changed is what happens to a notification the bot could not send, and
what the log says about it.

## Upgrading

Install 0.2.2 over 0.2.1. That is the whole of it:

- Your settings, the allowlist, the chats, the pending requests, the message each chat
  holds and every printer's granted control are all kept. There is no migration to run
  and nothing to re-enter.
- The module rewrites its own store the first time 0.2.2 starts. If you keep a copy of
  that file, note that a 0.2.1 build will refuse it afterwards rather than read it
  wrongly — the refusal is deliberate, and 0.2.2 reads it as it is.

## What changed

**A notification that never went out is not lost any more.** On 2026-12-02 a print
finished at 15:15 while the bot was rate-limited by Telegram. The message was queued, the
module was restarted at 17:06, and the finished print was never mentioned — the queue died
with the process and the store already recorded the print as announced, so nothing ever
asked again. A notification is now written down in the module's own store before it is
handed to the queue, and its row is removed only when Telegram has taken it. Every start
replays what is still waiting, up to six hours old; anything older is dropped with one
line in the log saying how many, because a print from yesterday is not news.

Two things follow from that which are worth knowing:

- A replayed message carries no `[Card]` or `[Mute this printer]` buttons. It is the
  message and the words; the buttons belong to a live screen, which a restart cannot
  promise.
- If Telegram has asked the bot to wait, the replayed message waits with everything else
  rather than trying to push through the wait. A quiet spell after a restart is the rate
  limit, not a lost message.

**The log tells the truth.** A line now reads `queued for chat …` when the message is only
waiting its turn, `delivered to chat …` when Telegram has accepted it, and `could not
deliver to chat …` with the reason when it has not. Nothing says a message was sent until
the send itself returned. This is the log line that hid the problem: it said
`sent to chat 502225909: ✔ Hermes MK4 finished …` at 15:15:46, and the chat was empty.

**`GET /status` counts what did not arrive.** The notifications block now carries
`failed` beside `sent` and `skipped`: the messages Telegram or the queue refused since
this start. Every one of them is still written down and will be replayed.

## Under a rate limit

Nothing to do. The board still repaints at most once every ten seconds, and when Telegram
names a wait the whole queue holds until it has passed. What is new is that a message
caught by that wait is kept rather than dropped, and a restart no longer ends it.

## What it sends to Telegram

Printer names and ids, states, job progress and time left, file name, material,
temperatures and their targets, z height, the wording of any dialog a machine is waiting
on and of any command it refuses, how a print ended, how long it took and how much
filament it used, and the ids, names and usernames of the people you admitted and of those
waiting to be let in. The token travels in the request path over HTTPS. Nothing else
leaves your network, and the extension listens on no port of its own.
