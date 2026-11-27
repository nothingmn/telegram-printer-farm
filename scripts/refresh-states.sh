#!/bin/sh
# Capture the device-state vocabulary this build holds, from a live Connect server.
#
#   sh scripts/refresh-states.sh [base-url] [connector]
#
#   base-url    where the core answers; default http://127.0.0.1:8080
#   connector   the connector type's short name, as the device record's driver
#               spells it; default xbuddy
#
# What it does, and why it is a script rather than a call in the module:
#
#   GET /api/v1/vocabularies/device-states publishes, per connector type, every
#   state a printer reports and the verbs each state accepts. That table is the
#   guard: it is what decides whether [Pause], [Resume] and [Stop] exist on a card.
#   A module cannot ask for it at run time — the route is a person's HTTP surface and
#   a module has no address for it and no principal to ask with — so the module
#   carries a capture, and this script re-takes it.
#
# It is a read. It writes nothing on the server, sends no verb to any printer, and
# needs no credential: the route answers without one.
#
# Afterwards:
#   1. run the four gates (docs/agent-contract.md §4)
#   2. read the three verbs this prints per state and check them against what the
#      firmware does
#   3. commit device-states.json with the date it says it was captured
set -eu

BASE=${1:-http://127.0.0.1:8080}
CONNECTOR=${2:-xbuddy}

HERE=$(cd "$(dirname "$0")/.." && pwd)
TARGET=$HERE/internal/bot/device-states.json
RAW=$(mktemp)
trap 'rm -f "$RAW"' EXIT

echo "reading $BASE/api/v1/vocabularies/device-states"

if ! curl -fsS "$BASE/api/v1/vocabularies/device-states" > "$RAW"; then
	echo "FAIL  the server did not answer. Is the core running, and is the address right?" >&2
	exit 1
fi

python3 - "$RAW" "$CONNECTOR" "$TARGET" "$BASE" <<'PY'
import json
import sys

raw, connector, target, base = sys.argv[1:5]

document = json.load(open(raw))
items = document.get("items") or []

wanted = [item for item in items if connector in (item.get("connectors") or [])]
if not wanted:
    names = sorted({name for item in items for name in (item.get("connectors") or [])})
    sys.exit(f"FAIL  no entry names the connector {connector!r}; this build serves {names or 'none'}")

item = wanted[0]

capture = {
    "vocabulary": "device-states",
    "captured_at": __import__("datetime").date.today().isoformat(),
    "source": f"GET {base}/api/v1/vocabularies/device-states",
    "connector": connector,
    "guarded": bool(item.get("guarded")),
    "states": [
        {key: state[key] for key in ("state", "display_name", "accepts") if key in state}
        for state in item.get("states") or []
    ],
    "transitions": item.get("transitions") or [],
}

if not capture["states"]:
    sys.exit("FAIL  that entry declares no state")

with open(target, "w") as handle:
    json.dump(capture, handle, indent=2)
    handle.write("\n")

print(f"wrote {target}: {len(capture['states'])} states, {len(capture['transitions'])} transitions, guarded={capture['guarded']}")
print()
print("the three verbs this bot sends, and the states that accept each:")

for verb in ("core.command.pause_print", "core.command.resume_print", "core.command.stop_print"):
    states = [state["state"] for state in capture["states"] if verb in (state.get("accepts") or [])]
    print(f"  {verb.rsplit('.', 1)[-1]:<12} {', '.join(states) or 'none'}")
PY

cat <<'NEXT'

next:
  1. the four gates, in the Go container (docs/agent-contract.md §4)
  2. check the three lines above against what the firmware actually does
  3. commit internal/bot/device-states.json with the date it now carries
NEXT
