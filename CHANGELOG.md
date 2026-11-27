# Changelog

What an operator sees change when they upgrade this module, newest release first.
`version:` in `module.yaml` is the newest heading below.

Write the entry in the same change as the code. One bullet per behaviour a person
outside this repository can observe: a route, a setting, a screen, a refusal. Name
the route and the setting key, never a function or a file.

## 0.2.0 - unreleased

### Added

- The bot answers in a group chat with the staff. `/start` is the menu: `[Fleet]`,
  `[Jobs]`, `[Alerts]`, `[People]`, `[Help]`.
- `/fleet` lists every printer on one line each — state, percent, time left, or
  `not reporting` and how long — with each printer's name as a button.
- A printer's card shows its state, file, material, progress, time left,
  temperatures and z, and offers `[Pause]` while it is printing, `[Resume]` while it
  is paused, `[Stop]`, and `[⟳ Refresh]`. Every screen edits the same message.
- `[Stop]` asks first, in place, naming how far the print has got, how long is left
  and what is loaded. The confirmation is good for sixty seconds and for the print it
  was drawn against.
- Notifications, as separate messages: a print starting, a print ending (finished,
  failed, cancelled, or `I don't know how it ended`), and a printer that needs a
  person. Each carries `[Card]` and `[Mute this printer]`.
- `/jobs` lists the last ten prints that ended. `/alerts` sets this chat's volume to
  everything, errors only or off. `/people` shows who is waiting and who is in, and
  lets an admin admit, refuse or remove.
- The door: a stranger's message or `/start` becomes a join request, and every admin
  gets a private prompt with `[Let in]` and `[Deny]`.
- The settings `admin_user_id` names the first admin. It is written into the module's
  own store at the first start and is not read again.
- The manifest asks for `operate`, because the card sends `pause_print`,
  `resume_print` and `stop_print`.
- `GET`/`POST /people`, `DELETE /people/{id}`, `GET`/`POST /chats` and
  `DELETE /chats/{id}`: the operator's own way in, for a script that would rather
  paste a user id than press a button.

### Changed

- The bot's state moved into one document with schema version 2. A version 1
  document is upgraded on the first start: its chats are kept, and the one-time
  pairing code is dropped because the door is now an admin's approval.
- `GET /status` answers what the bot is doing — who is allowed, who is waiting, each
  chat's volume, and how much of both the telemetry and the durable event stream has
  been read.

### Removed

- `POST /pairing`, and the pairing code that bound the first chat. A stranger can no
  longer let themselves in with a code read out of a log: an admin answers.
- The `message` setting, and `GET /telegram-printer-farm`: the scaffold's one line,
  replaced by the routes above.
