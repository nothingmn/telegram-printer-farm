# Telegram printer farm 0.2.13

The state word stays on the line.

## Upgrading

Install 0.2.13 over 0.2.12. Nothing to re-enter. The module's own file moves to schema version 4 on
first start; chats, people, screens, the prints already announced, notifications not yet delivered and
the poll's place all come through as they were, and the one thing that is new starts empty.

## What changed

A printer changing filament publishes `BUSY`, a nozzle at 240, the bed at room temperature and nothing
else. Every job path leaves its tree while that happens — no job state, no file, no progress — and
nothing in the tree says which of a filament change, heating, mesh levelling or calibration it is busy
with. The board used to draw that machine as its state word and no more, and during a change that read
to the person watching it as "still printing", which is the one thing it was not doing.

Every line now begins with the word the printer published — `BUSY`, `ATTENTION`, `PRINTING`, `IDLE`,
`FINISHED`, `PAUSED`, `ERROR`, or `unknown` when it published none — and behind it only what was
measured, in this order:

- the temperatures against their targets, `nozzle 240/240 C`, `bed 23/0 C`;
- `no filament loaded`, when the printer says the tool is empty;
- `changing filament`, when this module itself sent that printer a filament change in the last fifteen
  minutes — its own record of its own act, never a guess about what `BUSY` means;
- `last print fence.gcode at 62%, seen 2m ago`, when the module remembers a print on that printer and
  there is none there now.

The last of those is new. The module writes down the print each printer was seen running — the file,
how far it had got, how long it had been printing, and when it last saw it — in its own store, so a
restart in the middle of a change does not lose it, and draws it for half an hour. Those words say what
happened, never that it is happening.

A card says the same things and one more: how long the remembered print had been running. Its header
now always carries a state word, where it used to end in a dash for a printer whose record had none.

A line is held to 120 characters by dropping detail from its end. The state word is never dropped, and
neither is the printer's name.

A printer dropping into `BUSY` with no job behind it is redrawn within one pass of the board rather
than waiting for something else on it to change.

## What it sends to Telegram

The same kinds of fact as before: printer names and ids, state words, progress, time left, the file,
the material, temperatures, and z height. A remembered file name and its percent travel where a live
one already did, and `no filament loaded` and `changing filament` are this module's own words for
readings and for a button it sent. No new field leaves the module.
