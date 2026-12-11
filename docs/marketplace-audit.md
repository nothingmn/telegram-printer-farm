# Marketplace audit — telegram-printer-farm 0.2.0

Run against `docs/program/prusa-marketplace-rules.md` (R1–R18, §3 procedure) on 2026-11-28, at commit
`6a200d8`, on host `kevin`. Every row below is a route the code registers, and every verdict cites a
file:line or a test, not a recollection.

## Step 1 — the inventory, frozen

```
$ grep -rnE 'mux\.HandleFunc\(|HandleFunc\(|\.Handle\(' --include=*.go . | grep -v _test
./api.go:82:  mux.HandleFunc(held.method+" "+held.pattern, held.handler)   <- the table, in a loop
./api.go:88:  mux.HandleFunc("/", ...)                                     <- the 404 catch-all
```

The loop registers `table()` in `api.go`, which holds **7 route entries**; `openapi.json` declares
**5 paths** carrying the same **7 operations**. Counts agree:

| method | path | handler | mutates |
|---|---|---|---|
| GET | `/status` | `statusRoute` | no |
| GET | `/people` | `peopleRoute` | no |
| POST | `/people` | `addPersonRoute` | yes |
| DELETE | `/people/{id}` | `removePersonRoute` | yes |
| GET | `/chats` | `chatsRoute` | no |
| POST | `/chats` | `addChatRoute` | yes |
| DELETE | `/chats/{id}` | `removeChatRoute` | yes |

## Step 5 — the verdict table

| Route | Names a device? | Mutates? | Collection? | Action / `checks:` | Filtered by principal | Egress | Verdict |
|---|---|---|---|---|---|---|---|
| GET `/status` | yes — printer id, name, state, progress, timings | no | yes, printers | read; no action needed (R7 is non-GET) | **yes**, `visibleIDs(principal)` | none from this route | fixed (R10 counters) |
| GET `/people` | no | no | yes, people | read | n/a — people, not printers | none | pass |
| POST `/people` | no | yes | no (one person echoed) | `configure_resource`, declared | n/a | none | pass |
| DELETE `/people/{id}` | no | yes | no (id echoed) | `configure_resource`, declared | n/a | none | pass |
| GET `/chats` | no | no | yes, chats | read | n/a | none | pass |
| POST `/chats` | no | yes | no (one chat echoed) | `configure_resource`, declared | n/a | none | pass |
| DELETE `/chats/{id}` | no | yes | no (id echoed) | `configure_resource`, declared | n/a | none | pass |

Proofs:

- **R7 / R12** — every non-GET goes through `update()` (`api.go:338`), which refuses `runningApp() == nil`,
  refuses `current.store == nil`, then calls `authorized()`, which refuses an empty
  `routesapi.PrincipalOf(r)` and refuses when the host cannot answer. The action is
  `configure_resource` (`api.go:29`), declared under `checks:` in `module.yaml`. A viewer is refused;
  nothing is written first.
- **R8 / R10** — `/status` filters through `visibleIDs(ctx, principal)` and builds `printer_count`
  from the filtered slice. The watch/event counters were the one unfiltered total in the body and are
  now withheld unless the caller's visible set is everything the module reads (`app.watchStatus`).
- **R11** — mutation bodies are scalars (`{"removed": id}`, `{"id":…,"role":…}`); no collection is
  echoed, so there is nothing to filter.
- **R9** — no route resolves a *device* by id or name. `/people/{id}` and `/chats/{id}` address the
  module's own records, and an unknown id answers the same fault either way (`refuseStore`).
- **R14 / R15** — no bulk write, and no request field reaches a dial: the only value a body carries
  that ends up in a URL is the bot token, and the host is fixed by `DefaultBaseURL`.

## Step 6 — the shape pass

| shape | hits | verdict |
|---|---|---|
| `deviceapi.ListParams{` | none in this module | n/a — the fleet read is as the module, then filtered per caller |
| `routesapi.PrincipalOf` | `api.go` status/people/chats/authorized | each refuses an empty principal |
| `accessapi.Check` | `api.go:456` (configure), `internal/bot/control.go:179` (may I operate this printer) | both use the person or the module deliberately |
| `json.NewEncoder(w).Encode` | none — `answer()` is the only writer | n/a |
| dial sites | `internal/telegram/client.go` (`http.Client{`, `http.NewRequest`, `.Do(`) | **declared**, and `TestEveryDialIsDeclared` fails the build for a new one |

## Step 7 — declarations against the code

| declaration | call site | verdict |
|---|---|---|
| `permissions: observe` | fleet read, subscription | used |
| `permissions: operate` | `internal/bot/actions.go` pause/resume/stop | used |
| `checks: configure_resource` | `api.go:461` | used by all four writes |
| `egress host: api.telegram.org, ports [443]` | `DefaultBaseURL`, `checkDeclared` | used, and enforced in code |
| option `bot_token` (secret) | settings → `telegram.New` | used; never logged, never stored |
| option `admin_user_id` | `auth.Seed(adminID)` at first start | used; the store is the editor afterwards |
| option `farm_name`, `read_every` | board heading, fleet read interval | used |

`summary` says pausing and stopping need a per-printer grant; that is what the code does, and the
card withholds the verbs until `control.go` reads the grant.

## What this audit changed

1. **R5** — `sends:` disclosed names, state, progress, file names and people, but not the nozzle and
   bed temperatures, the z height, the material, or the dialog wording the card and attention
   messages actually carry. Rewritten to name them, and shortened to 267 characters after the host
   refused a 330-character line at `module add` (the ceiling is 300).
2. **R4** — the HTTP client had no redirect policy, so a 3xx would have carried the request and the
   token to another host. Redirects are now refused, and `checkDeclared` holds every call to the
   base host before it is dialled.
3. **R10** — the watch/event counters were totals over every printer the module reads. Now withheld
   when the caller cannot see them all.
4. **R18** — the changelog heading carried "unreleased"; it now carries the version's date.
5. Guards added: `TestEveryDialIsDeclared`, `TestARedirectToAnotherHostIsRefused`, and the manifest
   ceiling check in the release build.
6. `docs/release-body-0.2.0.md` written for the person installing (R17).

## Not covered here

- **§6, the pipeline** — the repository must be public for the build attestation, the signing key
  lives in a GitHub `release` environment, a trusted publisher must be registered, and the tag must
  end with `0.2.0`. None of that is done; there is still no remote.
- **R13, the UI** — this module ships no `ui/` bundle, so it has no UI surface to be load-bearing.
- **R6, declared caps** — the module declares no address slots; the only cap is `needs.memory_mib: 64`,
  which the host enforces.
- **A live principal test** — the two-principal fixture (2 visible, 1 invisible) has not been built:
  this instance holds one printer, so `/status` filtering is proved by the code path and its unit
  tests, not by two real grants.

## 0.2.1 — the four findings, and what holds each one

0.2.0 was rejected on four points. This section supersedes the rows above that the four touched:
`GET /people` and `GET /chats` no longer pass on access, and the `sends:` line was rewritten
again. Everything else above still stands as written for 0.2.0.

Each row names the finding as it was put, what changed, and the test that fails if the change is
undone. Those tests were checked by mutation: the change was reverted in a copy of the tree and
the named test was run against it, and it failed every time —

```
MUTATION api: TestAViewerReadsNoAllowlist failed as it should
MUTATION bind: TestOnlyAnAdminBindsAChat failed as it should
MUTATION user: TestAPauseConfirmationIsOnePersonsDecision failed as it should
MUTATION door: TestTheDoorDoesNotNameTheAdminToTheRequester failed as it should
MUTATION verb: TestAConfirmationForAVerbThisBotDoesNotSendIsRefused failed as it should
MUTATION err: TestARecordReadFailureKeepsTheHostsWordsOutOfTheChat failed as it should
```

| # | Finding | What changed | Test that holds it |
|---|---|---|---|
| 1 | A viewer could read the allowlist: `GET /status`, `/people` and `/chats` asked nothing about the caller. | All three go through a new `permitted()` / `mayConfigure()` pair in `api.go`, which asks the host `configure_resource` about `sink`, the same question the writes already asked. A caller it refuses gets `DENIED` (403) and nothing in the body. `openapi.json` declares the 403 on each read and no longer claims `view_resource`. | `TestAViewerReadsNoAllowlist` (`main_test.go`): a denying `accessapi` client, the three routes refused with `DENIED`, no `people`/`chats`/`printers` in any answer, the question asked about the caller, and the store file byte-identical afterwards. |
| 2 | The bot named an administrator in the chat of somebody who was not admitted, and quoted host error text in user-facing messages. | `door.unreachableAdmin` says "an administrator has to send me any message in a private chat once" and names nobody; the admin and the cause are in the log line above it. `adminName` is deleted with its last caller. `: "+err.Error()` is gone from every user-facing sentence in the bot package — the record, print, command and confirmation failures now say what happened and nothing more. | `TestTheDoorDoesNotNameTheAdminToTheRequester` (new `internal/bot/door_test.go`): a Telegram client that refuses the admin's DM, a requester chat that reads the instruction and no name or handle, an admin chat that was never reached, and a log that still names admin 2. `TestARecordReadFailureKeepsTheHostsWordsOutOfTheChat` for the error text. |
| 3 | `[Pause]` and `[Resume]` moved a machine on one tap, while `[Stop]` asked. | `Chat.AskPause` / `AskResume` call the shared `Chat.ask()`, which mints the nonce and sends nothing; `ConfirmVerb` (formerly `ConfirmStop`) sends whatever verb the nonce carries, refuses one whose `UserID` is not the caller's, and accepts only pause, resume and stop (`confirmable()`). `ConfirmPage` draws the right question and the right two keys per verb. The one-tap path (`Chat.act`) is deleted rather than left unused. | `TestPauseAsksBeforeItActs`, `TestAPauseConfirmationIsOnePersonsDecision`, `TestAConfirmationForAVerbThisBotDoesNotSendIsRefused`, and the existing stop tests, whose two-tap read counts were raised by one. |
| 4 | Any allowed person's command made their chat an audience, so a member's private chat could become the farm's noticeboard. | `runner.handle` binds only when `person.IsAdmin()`, and `callbacks.pressed` binds only when `doc.IsAdmin(press.From.ID)`. The `Queue` interface keeps `EnqueueCoalesced` from the repaint fix, so a chat's repeated repaints still collapse to one. | `TestOnlyAnAdminBindsAChat` (`runner_test.go`): a member's and an admin's `/fleet` in one run, the admin's chat bound, the member's not, and the member's command still answered. `TestAPressBindsTheChat` covers the press half for an admin. |

### The egress line

`sends:` grew from 267 to 298 characters (the ceiling is 300) to name what the module actually
puts on the wire beyond what 0.2.0 declared: printer ids beside their names, the machine's own
refusal wording beside its dialog, the job outcome, the printed duration, the filament used, and
the pending requesters as well as the admitted people. `python3 manifest-ceilings.py module.yaml`
answers `manifest prose within its ceilings`, and the release build runs it on the export.

## Second review round — 0.2.2 refused, 0.2.3 answers it

Two findings, both fair, and the first is a regression the seat introduced in its own fix
for the previous round.

| finding | what it was | what changed | held by |
|---|---|---|---|
| Chat registration | `bindSavedChats` registered every chat holding a saved screen at start-up, so a member's private chat that had shown `/fleet` became an audience after a restart | the repair is removed; a chat is bound only by an admin's command or button press | `TestASavedScreenDoesNotMakeAnAudience`, `TestOnlyAnAdminBindsAChat` |
| Data beyond `sends` | host error text in `/jobs` and the card; the module's principal and the grant request printed on a card and in `/help` | the error text is gone from chat (it stays in the log); the principal is declared in `sends`, and printer ids were already declared | `TestARecordReadFailureKeepsTheHostsWordsOutOfTheChat`, manifest ceiling check |

## Third review round — 0.2.3 refused, 0.2.4 answers it

| finding | what it was | what changed | held by |
|---|---|---|---|
| Removal stopped acting, not receiving | `RemovePerson` kept the person's bound private chat, their saved screen and their queued notifications, so a removed admin's chat still received everything and their board kept being rewritten | removal now drops the chat, the view, the confirmations and the outbox rows for that chat; `SpeaksIn` refuses any chat that is neither bound nor an admitted person's private chat, and both the repainter and the outbox replay ask it; a start-up pass prunes what earlier releases left behind | `TestRemovingAPersonTakesTheirChatAndWhatsWaitingForIt`, `TestSpeaksInIsBoundOrAdmitted`, `TestAChatThisBotDoesNotSpeakInIsNotRepainted` (proved to bite: with the guard disabled it reports "1 chats were repainted…"), `TestPruneRemovedDropsWhatAnOlderReleaseLeft`, `TestPruneRemovedLeavesSomebodyWhoCameBack` |
| Store errors quoted the data path | four command handlers answered a failed write with the error text, which carries the module's data directory | the text goes to the log; the chat says the change could not be saved | the four handlers read; no chat text carries an `err` |

## Approved at 0.2.5, with two conditions — 0.2.6 answers them

| condition | what it was | what changed | held by |
|---|---|---|---|
| A refused delete must take the old screen's buttons away | Telegram refuses to delete a message older than 48 hours; the screen stayed with working buttons, so a stale key answered into the current screen | on a failed delete the module calls `editMessageReplyMarkup` with no buttons: text stays as history, keys do not | `TestAnOldScreenThatCannotBeDeletedLosesItsButtons` (proved to bite: without the fallback it reports "the buttons of the screen left behind were not removed: cleared []") |
| Delete only after the new message id is saved | the delete could remove the replaced screen while the store still held it as the chat's screen, leaving a restart to repaint a message that no longer exists | `remember` now answers whether the write landed, and `PaintFresh` returns without deleting when it did not | `TestTheOldScreenGoesOnlyAfterTheNewIdIsSaved` (the assertion runs inside the delete call; with the save removed the replaced screen is not deleted at all) |

## 0.2.7 — the printer's attention code reaches the chat

| what | where it comes from | how it reads | held by |
|---|---|---|---|
| the dialog's code, buttons and (when sent) its words | the reserved `/dialog/*` subtree of the device state tree; an MK4 sends code and buttons and no text | `Dialogue` on the snapshot | `TestTheDialogComesOutOfTheStateTreeAsTheMachineSentIt`, `TestAFirmwareThatSaysWhatItWantsIsCarried`, `TestADialogThatClearsStopsAsking` |
| a sentence for twenty-three faults | a table keyed on the last three digits of the code, so every model that shares a fault reads the same | our words, never Prusa's | `TestTheSteelSheetAndTheWrongFilamentAreCodesThisTableKnows`, `TestTheSameFaultReadsTheSameOnEveryPrinter` |
| an unknown code | not guessed at | the number plus `help.prusa3d.com/en/<code>` | `TestACodeNobodyKnowsReadsAsACodeAndALink`, `TestACodeThisTableDoesNotKnowIsCarriedNotGuessed` |
| the machine's own words | `/dialog/title`, `/dialog/text` where a firmware sends them | shown instead of the table's sentence, with the code after it | `TestTheMachinesOwnWordingWins` |

`sends` was rewritten to declare the code, the buttons and the help link, within the same
300-character ceiling.

## 0.2.8 — one attention cycle is one message, and the machine's buttons answer it

| what | where it comes from | how it reads | held by |
|---|---|---|---|
| the settle of a row the host ended because the printer dropped into ATTENTION | `Asking`, asked per printer and answered from the feed's last reading of the dialog subtree | nothing is announced: the message with the buttons on it is the news | `TestASettledFrameWhileThePrinterIsAskingIsSilent` |
| the start that follows it | the same printer and the same file, within fifteen minutes of that row | `▲ Hermes MK4 · resumed · dragon.gcode` | `TestAPrintThatCarriesOnReadsAsResumed`, `TestAStartOfAnotherFileIsAStart`, `TestAStartLongAfterTheInterruptionIsAStart`, `TestARestartForgetsTheInterruption` |
| a settle with no outcome and no dialog up | the platform's `unknown` outcome | `the print ended and the printer did not say how`, with the last progress | `TestAnUnknownEndIsNeverAFailure` (the existing sentence, rewritten) |
| the dialog's buttons on the notification | `events.Event.Dialog.Buttons`, one key per label, three to a row | `dq:<code>:<index>`; the label never travels in the payload | `TestANeedsYouMessageCarriesThatDialogsButtons`, `TestADialogsButtonsStayInsideOnePayload` |
| a press on one of them | the record's `/dialog/*` subtree, re-read now, never the reading the message was drawn from | `Ignore on Hermes MK4?` with the fault table's sentence, `Confirm`, and the label itself; nothing sent | `TestADialogPressDrawsAConfirmationAndSendsNothing`, `TestAnAdminPressingADialogButtonDrawsTheConfirmation` |
| a press with no question, or beyond the live buttons | the same read | `That question is no longer on the printer. Nothing was sent.`, buttons removed | `TestADialogPressWithNoQuestionOnThePrinterIsRefused`, `TestADialogPressBeyondTheLiveButtonsIsRefused` |
| a press from somebody who is not an admin | the store, re-checked at the press | the existing refusal, and no command | `TestANonAdminPressingADialogButtonIsRefused` |
| a press without the operate grant | `Chat.permission`, the same question the card asks | the card's refusal and the exact `POST /api/v1/grants/device/<id>` request, and no command | `TestADialogPressWithoutTheOperateGrantNamesTheGrant` |
| the second press | the live label and the live dialog id | `core.command.dialog_action` with `button` and `dialog_id`, and nothing else | `TestTheSecondPressSendsTheMachinesButton` |
| a label that has moved on | the digest of the label the confirmation was drawn for | `The question changed…`, nothing sent, the live buttons put back | `TestAConfirmationWithAnotherQuestionIsRefused` |
| Cancel | the code kept for that chat's message | the attention line and the machine's buttons again | `TestACancelPutsTheQuestionBack` |

The sentences a person reads about a fault — the notification, the consequence under the
confirmation, and the line Cancel puts back — come from one place: the fault table for the
code, in this module's own words. Nothing in the button path is keyed by a
code, which is what `TestANeedsYouMessageCarriesThatDialogsButtons` holds by announcing the
sheet question and the filament question one after the other and reading each message's
keys.

`sends` is unchanged: the button labels were already declared as `buttons or wording`, and
the two values that answer a dialog go to the printer and never to Telegram.

## 0.2.9 — an end with no outcome is not news, one start is one print, and the buttons travel

Live evidence from the operator's own printer: ten job rows in one day, six of them the
same five-hour file alternating with an eight-minute one, every one idle with no outcome
and no start or end time; and a needs-you notification that arrived with the dialog's code
and no buttons, because this host's `issues.changed` carries the code alone. Two rows of
the 0.2.8 table above are superseded by the first three rows here.

| what | where it comes from | how it reads | held by |
|---|---|---|---|
| a settle with no outcome, with a dialog up or without one, or a settle that named none | the platform's `unknown` outcome, which this host writes for every row its job pointer leaves behind | nothing is announced; the file and the moment are noted per printer and the printer's running file is left alone | `TestAnUnknownEndIsAnnouncedNowhere`, `TestAnUnknownSettleIsAnnouncedNowhere` |
| a start naming the file the printer is already reported as running | `running`, per printer, in the notifier's memory | nothing is announced, and one log line says the printer is already reported as running it | `TestASecondStartOfTheSameFileIsSilent` (silence at three minutes, so the running file is the only thing that can be doing it) |
| a start naming a different file inside two minutes of an announced start | `startedAt`, per printer, and `FlapWindow` | nothing is announced, and one log line says the previous start was moments ago; past the window the same frame announces normally | `TestAStartOfAnotherFileMomentsLaterIsThePointerFlapping` |
| a start after a print that really ended | `forget`, called for finished, failed and cancelled and never for an unknown end | announced at once, however soon it comes: the printer is free | `TestAFinishedPrintFreesThePrinterForTheNextStart` |
| the buttons on a needs-you message the event carried none of | `Options.DialogLabels`, wired in main to `Snapshot(deviceID).Dialogue.Buttons` | the machine's own labels, in its order, three to a row, as `dq:<code>:<index>`; the sentence names the same labels | `TestANeedsYouMessageTakesItsButtonsFromTheMachineWhenTheEventHasNone` |
| a needs-you message with no live labels at all | the same read, empty for a printer this module has no reading of | `Card` and `Mute this printer`, exactly as before | `TestANeedsYouMessageWithNoLiveButtonsKeepsTheCardAndTheMute` |
| the event carrying its own buttons | `events.Event.Dialog.Buttons` | unchanged, and it still wins: a frame that listed the buttons listed the ones the machine had when it published | `TestANeedsYouMessageCarriesThatDialogsButtons` |
| the press on one of them | the record's `/dialog/*` subtree, re-read at the press | unchanged; `DialogLabels` is read for the message only and the handler was not touched | `TestADialogPressDrawsAConfirmationAndSendsNothing`, `TestADialogPressBeyondTheLiveButtonsIsRefused` |

`sends` is unchanged at 298 characters: the button labels were already declared as `buttons
or wording`, no new field travels, and the only thing that stops going to Telegram is the
line for a print that ended with no outcome — which was covered by `outcome`.

## 0.2.10 — the dialog id, as the printer published it

| what | why | held by |
|---|---|---|
| `/dialog/id` is read as a token, not as text | the id is a number and the answering command takes an integer; reading it as text yielded an empty id, which the host refused as malformed, so a press did nothing at the printer | `TestANumericDialogIDReachesTheCommand` (proved to bite: with the old reader it reports "0 commands carried arguments, want one") |
| a question with no id is refused, not sent | a command cannot be built without an integer id, and sending an empty one fails at the host with wording nobody can act on | `TestAQuestionWithNoIDIsNotAnswered` |

## 0.2.11 — the repeat window is keyed on the fault

| what | why | held by |
|---|---|---|
| the "needs you" window keys on device and fault code, not the device alone | a cleared filament mismatch opened a ten-minute window that swallowed the next, different fault, so the operator was told about the first and not the second | `TestASecondFaultInsideTheWindowIsStillNews` (proved to bite: with the printer-only key it reports "1 messages for two different faults, want 2"), `TestTheSameFaultIsStillSaidOncePerWindow` |

## 0.2.12 — one key per choice

| what | why | held by |
|---|---|---|
| the confirmation draws `Confirm LABEL` and `Cancel`, one row | three buttons where two carried the same answer put a machine's "Abort" beside "Confirm", reading as aborting the print rather than sending the machine's Abort | `TestADialogPressDrawsAConfirmationAndSendsNothing` (asserts one row, the label inside Confirm, Cancel carrying dn) |

## 0.2.13 — the state word stays on the line

| what | why | held by |
|---|---|---|
| every printer line opens with the state word the machine published, and "unknown" when it published none | during a filament change the tree carries `BUSY` and no `/job` path at all, so a line made of a job said nothing a person could read as anything but "still printing" | `TestABusyPrinterWithNoJobSaysSoWithWhatItMeasured` (proved to bite: with the measured detail dropped it reports "the line reads \"Hermes MK4 — BUSY\" and does not say \"nozzle 240/240 C\""), `TestAPrinterThatPublishedNoWordSaysUnknown` |
| the print each printer was last seen running is kept in the module's own store and drawn for half an hour | a machine standing between prints has nothing in its tree to say which one, and a restart in the middle of a change is when that matters most | `TestAPrintRememberedHalfAnHourAgoIsNotDrawn` (proved to bite: without the window it draws "last print fence.gcode at 62%, seen 31m ago"), `TestALineDrawsThePrintAPrinterWasStandingBetween`, `TestARememberedPrintSurvivesAReopen` |
| "changing filament" is drawn only from the module's own record of a button whose label and fault both name a change of filament | `BUSY` covers heating, levelling and calibration, so anything said about *why* has to come from the module's own act and not from the word | `TestAChangeOfFilamentIsWrittenDownOnlyWhereTheQuestionIsAboutFilament`, `TestTheModuleWritesDownTheChangeItAskedFor`, `TestAFilamentChangeIsDrawnOnlyWhenThisModuleAskedForOne` |
| a line is held to 120 characters by dropping detail from its end | a wrapped board is a board nobody reads down, and dropping from the front would take the state word with it | `TestALineIsHeldToItsWidthAndKeepsItsStateWord` |
| a printer dropping into `BUSY` with no job repaints within one pass | the defect was a board that only redrew when a job moved | `TestAPrinterDroppingIntoBusyRepaintsTheBoardWithinOneTick` |
| the schema 4 upgrade adds an empty memory and keeps everything a version 3 document holds | a module that has just been upgraded has seen nothing printing, and a row invented there would be a job nobody printed | `TestAVersionThreeDocumentIsUpgraded` |

## 0.2.14 — the printer's word, not ours

| what | why | held by |
|---|---|---|
| an accepted verb that has not moved the printer is described by the word the printer is reporting, and the stop's cost stays in the sentence | the operator's stop was taken by the host and his printer sat on `PRINTING` for minutes; the card said "has not confirmed it yet", which blamed this module for the printer's own state | `TestAVerbThePrinterHasNotAcknowledgedNamesTheWordItIsStillSaying` (proved to bite: with the old sentence it reports "the card does not name the word the printer is reporting: Pause sent · the printer has not confirmed it yet."), `TestAStopThatIsNotAcknowledgedNamesPrintingAndKeepsTheCost` |
| the wait after a verb is five seconds, one read every half second, settling on the read that moves | a printer writes and publishes the state a moment after it takes the verb, and the nine hundred milliseconds this used to allow called a printer that was thinking about it silent | `TestAVerbWaitsPastASecondForThePrinterToMoveAndStopsAsSoonAsItDoes` (proved to bite: with the window back to half a second it reports "the wait answered \"PRINTING\" after 500.6ms, want the state the printer reached") |
| a command outstanding is drawn on the card as one line and dropped when the state word moves, after five minutes at most | a press that has not landed looked like a press that did nothing, and the operator pressed again | `TestAnOutstandingCommandIsDrawnOnTheCardUntilTheWordMoves` (proved to bite: with the line suppressed it reports "repaint 0 lost the wait"), `TestAWaitOlderThanFiveMinutesIsNotDrawn` |
| `Reset` is offered only on a printer that says `PRINTING` with a printed time that has not moved for a minute and a nozzle that is not being held hot | the platform advertises `core.command.reset_printer` and the module had no way to send it; offered any wider, it would be a destructive key on a working printer | `TestResetIsOfferedOnlyOnAWedgedPrinter` (proved to bite: with the wedge condition removed it reports "a printer that is making progress was offered Reset" and the same for a paused printer, a single reading and a hot nozzle) |
| the reset confirmation and the press both re-check that the printer still looks wedged, and the verb is sent with no arguments | a card from a minute ago is a message from the past, and a machine that has recovered must not be reset by a stale button | `TestAConfirmedResetIsRefusedWhenThePrinterRecovers` (proved to bite: with the re-check removed it sends `core.command.reset_printer` to a printer reporting `IDLE`), `TestResetSendsTheCommandWithNoArgumentsAndSaysWhatThePrinterReports` |
| `Reset` is an admin's key and takes the same operate grant as every other verb | it gives up the print on the bed, and a member already has Stop for that; the grant question is the platform's and is asked the same way | `TestANonAdminCannotResetAPrinter`, `TestAPrinterThisModuleMayNotOperateIsNotOfferedAReset` |
| the wait line and the Reset key are part of what a repaint compares, not only of what a card draws | a wedged printer publishes nothing that changes, so a card open on it would never redraw to offer the way out | `TestAnOutstandingCommandIsDrawnOnTheCardUntilTheWordMoves` (the line survives three repaints and is gone on the one after the word moved) |


## 0.3.0 — one console, one live message per printer, and a pin

The route table is unchanged: `api.go` still registers 7 operations over 5 paths, and
`openapi.json` declares the same 5 paths and 7 operations, so the inventory at the top of this
document still holds. What changed is the Telegram side, which no route describes.

| what | why | held by |
|---|---|---|
| a chat holds one console message and one message per printer, and every screen is an edit of one of them | a screen that was posted and deleted left the history growing on its own, and a replaced screen older than 48 hours could not be deleted, so its buttons stayed live under stale text | `TestAConsoleThatWasNeverPostedIsPostedOnce`, `TestAPrintersMessageIsOnePerPrinter`, `TestAFullLifecycleIsOneMessagePerPrinterAndOneConsole` (proved to bite: with the edit path disabled it reports "5 messages were posted over a whole lifecycle, want 2") |
| a printer's message is pinned once, when it is posted, and the console never is | the cards are what a person watches, and a second pinned thing at the top of the chat would compete with them | `TestThePinnedMessageIsThePrintersOwn`, `TestAPrintersMessageIsPinnedOnceHoweverOftenItMoves` (proved to bite: with a pin added to the edit path it reports "the pins were [2 1 2 1 2 1 2], want one") |
| a refused pin is one log line and never a failed paint | Telegram refuses a pin in a chat where the bot may not manage pinned messages, and the card is the thing the chat came for | `TestARefusedPinDoesNotBreakTheCard` |
| a notification is a line inside that printer's message, written down before it is drawn and dropped after the edit returns | the operator chose one message per printer over a message per event, and accepted that Telegram does not notify for an edit | `TestANotificationEditsThePrintersMessageAndSendsNothing`, `TestAFinishedPrintIsALineInThePrintersMessage`, `TestALineThatNeverReachedAMessageSurvivesTheProcessThatQueuedIt` |
| the line goes by itself when its window passes, with no restart | five minutes of news in a card read an hour later is clutter | `TestTheLineGoesWhenItsWindowPasses` (proved to bite: with the expiry dropped it reports "the line is still on the message after its window") |
| a change to one printer repaints that printer's message and no other | a chat holding several cards would otherwise spend its edits on pictures that did not move | `TestTwoPrintersGetTwoMessagesAndEachIsEditedForItsOwn` (proved to bite: with every message marked for any printer it reports "one printer changing painted 2 messages, want 1") |
| a command touches no printer's message, and a printer's change touches no console screen that is not made of a reading | the console is where commands are answered; the fleet and the alerts are the two screens that are a reading | `TestACommandEditsTheConsoleAndAPrinterChangeDoesNot` |
| a press is answered in the message it came from, including the page for a printer that has left the farm | a person who pressed a key under a card is looking at that card | `TestAPressOnTheCardsMessageDrawsThere`, `TestAPressOnACardWhosePrinterHasGoneDrawsInThatMessage` |
| a message somebody deleted is posted once more and its new id is remembered | the alternative is a module editing a message that is not there for the rest of a print | `TestADeletedCardIsRepostedOnceAndRemembered` |
| the store is schema version 5, with several views per chat keyed by chat and device, and every id survives a reopen | a restart must repaint the same messages rather than post a second set for ever | `TestAChatWithManyViewsKeepsEveryIdAcrossAReopen`, `TestAVersionFourDocumentIsUpgraded` |

### The egress line

The host the module talks to has not changed: `api.telegram.org:443`, outbound, no webhook, no
listening port. The `why:` line was rewritten to say what the module actually does there now — it
edits the console and each printer's message and pins each printer's message once — and it is 182
characters, inside the 200-character ceiling. `sends:` is unchanged and still inside its 300:
pinning carries a message id the module already holds, and nothing about a printer travels in an
edit that did not travel in a send. `python3 manifest-ceilings.py module.yaml` answers
`manifest prose within its ceilings`.

### Not covered here

- Nothing has been run against a live bot or a live instance in this release either; every claim
  above rests on the harness, the fakes and the `httptest` server in `internal/telegram`.
- The pin is declared by host and port, which is what the manifest can express; a reviewer looking
  for `pinChatMessage` by name will not find it in `sends:`, because no printer data is in it.

## 0.3.1 — a card can be asked for again

| what | why | held by |
|---|---|---|
| asking for a card posts it fresh, deleting the one it replaces | Telegram tells a bot nothing when a person clears their history, and an edit to a hidden message succeeds, so the module could not see its card had become invisible | `TestACommandIsAnsweredWhereThePersonIsLooking`, `TestAPrintersMessageIsOnePerPrinter` (reopening posts a fresh card and the replaced one is removed) |
| a printer that has left the farm is answered in place | there is no printer to post a card for | `TestAPressOnACardWhosePrinterHasGoneDrawsInThatMessage` |
| every posted printer message is pinned | a card nobody can find is a card nobody has | `TestAPrintersMessageIsPinnedOnceHoweverOftenItMoves`, `TestARefusedPinDoesNotBreakTheCard` |

## 0.3.2 — the chat answers a stray word, and the console carries the news

Both findings came from the operator using it, not from a review: neither is a new permission, route or
setting, so the manifest and `openapi.json` are untouched apart from the version string.

| what | why | held by |
|---|---|---|
| a message that is not a command draws the fleet into the console | he typed a stray word at a module he was not sure was alive and got nothing back, which reads exactly like a process that has fallen over | `TestAPlainMessageRefreshesTheFleet` (proved to bite: with the refresh removed it reports "a plain message left the console on {0 0  0 }"), `TestAPlainMessageFromAStrangerDrawsNothing` |
| the console carries the lines of every printer its screen shows, from the same memory the card reads | the card carried the news and the console — the message he was actually reading, on the fleet — said nothing, so the two could disagree for the five minutes a line lives | `TestTheConsoleCarriesTheLineWhileItShowsTheFleet` (proved to bite: with the console left unmarked it reports "a start painted 1 messages, want the console and the card"), `TestAFullLifecycleIsOneMessagePerPrinterAndOneConsole` |
| the lines above a message are measured against the room its screen leaves | a message is 4096 characters and a fleet of ten printers is close to it; a line that does not fit is left out and its row left in place for a later paint | `TestTheConsoleCarriesTheLineWhileItShowsTheFleet` (the row is taken up once, by whichever message draws it) |
| no message is added to a chat by either fix | the message model the operator chose is one console and one card per printer, and a chat with ordinary conversation in it must not collect a screen per word | `TestAFullLifecycleIsOneMessagePerPrinterAndOneConsole` counts `SendMessage` calls over a whole lifecycle |

### Not covered here

- Both fixes are edits, so nothing about them can be seen by a reviewer reading `sends:` or `egress`:
  neither adds a host, a field on the wire, or a message that did not already exist.
- `operate` is unchanged and still the only permission the verbs rest on.

## 0.3.3 — the review's note: a dialog is bounded where it is read

0.3.2 was approved and installed from Connect. The review carried one note:

> Please cap and fold to one line what a device reports as a dialog (code, buttons, title, text;
> `internal/printer/printer.go:131-178`).

That was right, and it was true of both roads a dialog travels. The heading and the body were folded
only where they were drawn, the code and the button labels were not folded at all, and no field was
capped anywhere — so a machine publishing a paragraph, or a label with a newline in it, could open a
gap in a card, break a key, or put a kilobyte into a message and into a log line.

| what | why | held by |
|---|---|---|
| the four fields a device reports as a dialog — code, button labels, heading, body — are folded onto one line and cut to 32, 64, 100 and 200 characters where the dialog is read | a state tree is the device's own data and nothing in it is bounded, while everything below it ends up in a chat message, a Telegram key or a log line | `TestWhateverADeviceSaysAsADialogIsOneBoundedLine` (proved to bite: with the cap removed it reports "the code is 65 runes, past the 32 a message holds") |
| the same four fields on the platform's event frame are bounded to the same ceilings | the same dialog arrives twice — off the printer's record and off `issues.changed` — and a notification must not be allowed to be longer than the card it agrees with | `TestADialogsWordingComesOutAsOneBoundedLine` (proved to bite: with the clips removed it reports "the machine's words are 2759 runes, past the 200 a line carries") |
| the dialog id is not shortened | it is the machine's own number and a `dialog_action` carries it back; a trimmed id answers a question the printer is not asking | the same test asserts the id survives exactly as published |
| a button label keeps its place in the list even when the machine left it empty | the place is what a press carries, so dropping an entry would make every button after it answer for its neighbour | `TestADialogsWordingComesOutAsOneBoundedLine` (the empty label stays, the ones after it keep their index) |
| the ceiling counts the ellipsis, in both packages | two clamps that count differently is two answers to "how long may a line be" | `clipText` and `printer.clipped` share the rule; the test asserts the character count a person reads |

### The one stated limit

The module answers a dialog with the label the machine published, and the label it sends is the one read
here. A firmware whose button labels ran past 64 characters would therefore be shown trimmed, answered
with the trimmed label, and refused by the host — a sentence in the chat rather than a button that does
nothing. No printer this module has met comes near it, and Telegram itself refuses a key past 63
characters, so the ceiling is above what a key can display anyway. This is a limit taken with eyes open,
not an oversight.

### The egress line

Unchanged, and it had to be: the same fields travel and only their length is now stated, so `sends:`
still reads "attention codes with buttons or wording" and stays inside its 300 characters.
`python3 ../manifest-ceilings.py module.yaml` answers `manifest prose within its ceilings`. No host, no
port, no route and no setting changed, so `openapi.json` differs only in the version string.

### Not covered here

- Nothing on this release was exercised against a real dialog on the operator's printer: no machine was
  in ATTENTION tonight, and the review note is about a case no live firmware has yet produced. Every
  claim above rests on the harness.
