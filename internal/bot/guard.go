package bot

import (
	_ "embed"
	"encoding/json"
	"fmt"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
)

// deviceStates is a capture of the host's device-state vocabulary: the states a
// printer of one connector type reports, and the verbs each state accepts.
//
// It is DATA and not a rule written in Go, and that is the whole point. The guard
// that decides whether [Pause] may be offered is the host's own published table,
// and connectorapi.StateSet.Accepted — the SDK's decision function — reads it.
// Encoding "pause is accepted in PRINTING" in an if-statement here would be a
// second copy of a fact this build cannot see, and it would be wrong the first
// time a firmware moved a verb.
//
// The file came from GET /api/v1/vocabularies/device-states. A module cannot ask
// for it at run time: that route is a person's HTTP surface and a module has no
// address for it and no principal to ask with, so what this build holds is a
// snapshot, refreshed by hand — scripts/refresh-states.sh does the capture, and
// its header says what to check afterwards. A connector type the file does not
// name is one this build offers no verb buttons for, and /help says so rather
// than guessing.
//
//go:embed device-states.json
var deviceStates []byte

// capture is the shape the file is written in.
type capture struct {
	Vocabulary  string                     `json:"vocabulary"`
	CapturedAt  string                     `json:"captured_at"`
	Source      string                     `json:"source"`
	Connector   string                     `json:"connector"`
	Guarded     bool                       `json:"guarded"`
	States      []connectorapi.DeviceState `json:"states"`
	Transitions []connectorapi.Transition  `json:"transitions"`
}

// Guard answers whether a printer of one connector type, in one state, accepts
// one verb.
type Guard struct {
	sets       map[string]connectorapi.StateSet
	capturedAt string
}

// NewGuard builds a guard over the state sets of named connector types.
func NewGuard(sets map[string]connectorapi.StateSet) *Guard {
	if sets == nil {
		sets = map[string]connectorapi.StateSet{}
	}

	return &Guard{sets: sets}
}

// LoadGuard reads the capture this build carries.
func LoadGuard() (*Guard, error) {
	var held capture

	if err := json.Unmarshal(deviceStates, &held); err != nil {
		return nil, fmt.Errorf("bot: the device-state capture cannot be read: %w", err)
	}

	if held.Connector == "" || len(held.States) == 0 {
		return nil, fmt.Errorf("bot: the device-state capture names no connector or no state")
	}

	set := connectorapi.StateSet{States: held.States, Transitions: held.Transitions}

	// The SDK's own validation, run at start-up: a capture whose accepts lists
	// disagree with its transitions is a table this build must not read a
	// button from.
	if problems := set.Problems(); len(problems) > 0 {
		return nil, fmt.Errorf("bot: the device-state capture for %s is not a state set: %v",
			held.Connector, problems)
	}

	return &Guard{
		sets:       map[string]connectorapi.StateSet{held.Connector: set},
		capturedAt: held.CapturedAt,
	}, nil
}

// Accepts reports whether the guard accepts verb in state, for a printer of that
// driver. A driver this build holds no table for accepts nothing: the answer to
// "may I offer this button" is no, and the answer to "why" is in /help.
func (g *Guard) Accepts(driver, state, verb string) bool {
	if g == nil {
		return false
	}

	set, known := g.sets[driver]
	if !known {
		return false
	}

	return set.Accepted(connectorapi.StateName(state), connectorapi.Capability(verb))
}

// Knows reports whether this build holds a state table for a driver.
func (g *Guard) Knows(driver string) bool {
	if g == nil {
		return false
	}

	_, known := g.sets[driver]

	return known
}

// Drivers is every connector type this build holds a table for.
func (g *Guard) Drivers() []string {
	if g == nil {
		return nil
	}

	out := make([]string, 0, len(g.sets))

	for driver := range g.sets {
		out = append(out, driver)
	}

	return out
}

// CapturedAt is when the table was read off the host, for /help and the status
// route to say rather than imply.
func (g *Guard) CapturedAt() string {
	if g == nil {
		return ""
	}

	return g.capturedAt
}

// AcceptsVerb is the whole gate a control has to pass before it is drawn: the
// printer must declare the capability, and the guard must accept it in the state
// the printer is in now.
//
// Both halves are read live — the capability set is per device and per epoch, so
// a cached one describes a machine that may no longer be there — and a verb that
// fails either half has no button, which is why /help has a sentence about a
// missing button rather than a mystery.
func (g *Guard) AcceptsVerb(capabilities []string, driver, state, verb string) bool {
	if !holds(capabilities, verb) {
		return false
	}

	return g.Accepts(driver, state, verb)
}

// Why is the sentence a person reads when a control is missing. It names the
// half that refused, because "the button is not there" and "the printer would
// refuse it" are different things to go and fix.
func (g *Guard) Why(driver, state string, capabilities []string, verb string) string {
	if !holds(capabilities, verb) {
		return "this printer does not declare " + shortVerb(verb) + ", so there is no button for it"
	}

	if !g.Knows(driver) {
		return "this build holds no state table for the " + driver + " driver, so it cannot say which states accept " + shortVerb(verb)
	}

	if state == "" {
		return "the printer is not reporting a state, so there is no telling whether it would take " + shortVerb(verb)
	}

	return "the printer is " + state + " and does not accept " + shortVerb(verb) + " in that state"
}

// holds reports whether a capability set carries a verb.
func holds(capabilities []string, verb string) bool {
	for _, held := range capabilities {
		if held == verb {
			return true
		}
	}

	return false
}

// shortVerb is the verb without its namespace, for a sentence.
func shortVerb(verb string) string {
	for index := len(verb) - 1; index >= 0; index-- {
		if verb[index] == '.' {
			return verb[index+1:]
		}
	}

	return verb
}
