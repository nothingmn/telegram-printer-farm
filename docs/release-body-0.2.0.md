# Telegram printer farm 0.2.0

A Prusa Connect extension that puts a printer farm in a Telegram chat: one board that keeps itself
current, a card per printer, and a message when a print starts, ends or wants a person.

## Installing

1. In Telegram, talk to **@BotFather**, send `/newbot`, choose a name and a username ending in `bot`,
   and copy the token it gives you. Leave the group privacy setting at its default: this bot only
   needs the commands addressed to it.
2. Add the bot to the group your staff use.
3. In **@userinfobot**, read your numeric id from its answer (`Id: 123456789`).
4. Install the extension, and put the token and that number into its settings.
5. Send the bot `/start` yourself, in a private chat, once. A bot cannot open a conversation with
   somebody who has never messaged it, and this is what lets it reach you later when somebody asks
   to join.

## Letting people in

Staff who message the bot are not admitted automatically. Each one becomes a request, and every
admin is told who is waiting, with **Let in** and **Deny**. Anybody admitted may use every command
and act on every printer; `/people` lists who is in and can remove somebody, which is what to do
when a person leaves.

## Controlling a printer

Installing gives this extension **read** access to your printers. Pausing, resuming and stopping are
a separate grant, made per printer, by an administrator:

```
POST /api/v1/grants/device/<printer id>
{"relation": "operator", "subject": "sink:telegram-printer-farm"}
```

Until that grant exists, that printer's card shows no buttons and says so, with the exact request
and the printer's own id filled in, so nobody has to look an id up. Nothing else about the printer
is hidden.

## What it sends to Telegram

Printer names, states, job progress and time left, file name and material, temperatures, z height,
the wording of any dialog a machine is waiting on, and the ids and names of the people you admitted.
The token travels in the request path over HTTPS. Nothing else leaves your network, and the
extension listens on no port of its own.
