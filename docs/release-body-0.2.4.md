# Telegram printer farm 0.2.4

A patch release with one fix that matters and one that is tidiness. The board, the
printer cards, the notifications and the settings are the ones you already have.

## Upgrading

Install 0.2.4 over 0.2.3. Your settings, the allowlist, the chats you bound, the pending
requests, the message each chat holds and every printer's granted control are all kept.

If you removed somebody under an earlier release, the first start of 0.2.4 drops whatever
was left of them — their private chat, the board message in it, and any notification still
waiting — and logs one line saying how many chats it dropped. Nothing else changes on
upgrade.

## What changed

**Removing a person stops what they receive.** Removing somebody used to take them off the
allowlist, which stopped them sending commands, and left everything else where it was: if
an admin had bound their private chat, it stayed an audience for every notification; the
board message in it kept being rewritten on every print; and anything already queued for
them still went out. All three go now, at the moment of removal. The same check runs in
two places that had none — the screen repainter, and the replay of notifications a restart
interrupted — and both refuse a chat that is neither one an admin bound nor the private
chat of somebody admitted.

**A failed save no longer quotes the server path.** When the module could not write its
own store — muting a printer, changing a chat's alert volume, removing a person — the chat
carried the failure text, which includes the directory the module keeps its data in. It
now says the change could not be saved and to try again; the reason goes to the log.

## What it sends to Telegram

Unchanged: printer names and ids, states, progress, time left, file, material,
temperatures, z height, dialog and refusal wording, outcome, printed time, filament, this
module's principal, and the ids, names and usernames of admitted and waiting people. The
token is in the request path.
