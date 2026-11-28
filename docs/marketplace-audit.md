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
