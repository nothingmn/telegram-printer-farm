package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
)

// snapshot is one printer's reading with the three fields these rules are read
// from set.
func snapshot(id string, connected, stale, terminal bool, word string) printer.Snapshot {
	held := printer.Snapshot{
		ID:        id,
		Name:      "Hermes MK4",
		Connected: connected,
		Stale:     stale,
		State:     printer.Reading[string]{Value: word, Known: word != ""},
		Age:       45 * time.Second,
	}

	if !terminal {
		held.State = printer.Reading[string]{Value: word, Known: word != ""}
	}

	return held
}

// TestAPrinterThatGoesQuietMidPrintIsLost is the one transition no event carries:
// the host dates nothing and a machine switched off mid-print publishes nothing, so
// the reading's age is the only thing that says so.
func TestAPrinterThatGoesQuietMidPrintIsLost(t *testing.T) {
	before := map[string]printer.Snapshot{
		"abc": snapshot("abc", true, false, false, printer.StatePrinting),
	}

	after := []printer.Snapshot{snapshot("abc", true, true, false, printer.StatePrinting)}

	events := Derive(before, after, time.Now())

	if len(events) != 1 || events[0].Kind != Lost {
		t.Fatalf("a quiet print derived %+v, want one Lost", events)
	}
}

// TestAFinishedPrinterGoingQuietIsNotLost is the suppression rule: finished is a
// fact no later reading can retract, and announcing it would flap every time the
// staleness horizon crossed.
func TestAFinishedPrinterGoingQuietIsNotLost(t *testing.T) {
	before := map[string]printer.Snapshot{
		"abc": snapshot("abc", true, false, true, printer.StateFinished),
	}

	after := []printer.Snapshot{snapshot("abc", true, true, true, printer.StateFinished)}

	if events := Derive(before, after, time.Now()); len(events) != 0 {
		t.Fatalf("a finished printer going quiet derived %+v, want nothing", events)
	}
}

// TestTheFirstReadingIsABaseline is the restart rule: a module that starts while a
// print is running must not announce that the printer went quiet a tick later.
func TestTheFirstReadingIsABaseline(t *testing.T) {
	after := []printer.Snapshot{snapshot("abc", false, true, false, printer.StatePrinting)}

	if events := Derive(map[string]printer.Snapshot{}, after, time.Now()); len(events) != 0 {
		t.Fatalf("the first reading derived %+v, want nothing", events)
	}
}

// TestContactComingBackIsRegained is the other direction.
func TestContactComingBackIsRegained(t *testing.T) {
	before := map[string]printer.Snapshot{
		"abc": snapshot("abc", false, true, false, printer.StatePrinting),
	}

	after := []printer.Snapshot{snapshot("abc", true, false, false, printer.StatePrinting)}

	events := Derive(before, after, time.Now())

	if len(events) != 1 || events[0].Kind != Regained {
		t.Fatalf("contact coming back derived %+v, want one Regained", events)
	}
}

// TestAPrinterThatLeavesTheFarmDerivesNothing keeps a retired printer out of the
// contact rules: it is not offline, it is gone, and its record says so.
func TestAPrinterThatLeavesTheFarmDerivesNothing(t *testing.T) {
	before := map[string]printer.Snapshot{"abc": snapshot("abc", true, false, false, printer.StateIdle)}

	if events := Derive(before, nil, time.Now()); len(events) != 0 {
		t.Fatalf("a printer leaving the farm derived %+v, want nothing", events)
	}
}

// opener is a session that cannot open a stream. It is enough to build a feed:
// these tests read the fleet client's calls, not the bus.
type opener struct{}

func (opener) Open() (*wirerpc.Stream, error) { return nil, errors.New("no stream") }

// devices is a fleet listing with nothing in it.
type devices struct{}

func (devices) List(context.Context, deviceapi.ListParams) (deviceapi.Page, error) {
	return deviceapi.Page{}, nil
}

// caller is a session that answers the four device calls every one of them is.
type caller struct {
	method wirerpc.Method
	params json.RawMessage
	answer json.RawMessage
	err    error
}

func (c *caller) Call(_ context.Context, method wirerpc.Method, params any) (json.RawMessage, error) {
	c.method = method

	body, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}

	c.params = body

	if c.err != nil {
		return nil, c.err
	}

	return c.answer, nil
}

// TestCommandCarriesTheVerbAndTheDevice is the one call that acts: the verb is
// qualified, the device is named, and a refusal from the printer is answered rather
// than turned into a transport error.
func TestCommandCarriesTheVerbAndTheDevice(t *testing.T) {
	session := &caller{answer: json.RawMessage(`{"ok":true}`)}

	feed, err := printer.NewFeed(opener{}, devices{}, printer.Options{})
	if err != nil {
		t.Fatalf("feed: %v", err)
	}

	hands := NewHands(feed, deviceapi.NewClient(session))

	result, err := hands.Command(context.Background(), "abc", "core.command.pause_print")
	if err != nil {
		t.Fatalf("command: %v", err)
	}

	if !result.OK {
		t.Fatal("the printer's answer reads not-ok")
	}

	if session.method != deviceapi.MethodCommand {
		t.Fatalf("the call was %q, want %q", session.method, deviceapi.MethodCommand)
	}

	var sent deviceapi.CommandParams
	if err := json.Unmarshal(session.params, &sent); err != nil {
		t.Fatalf("the params do not parse: %v", err)
	}

	if sent.ID != "abc" || sent.Verb != "core.command.pause_print" {
		t.Fatalf("the command carried %+v", sent)
	}
}

// TestARefusedCommandIsAnAnswerAndNotATransportError keeps the distinction the
// platform draws: the call reached the device and the device said no, which a caller
// shows rather than retries.
func TestARefusedCommandIsAnAnswerAndNotATransportError(t *testing.T) {
	session := &caller{answer: json.RawMessage(`{"ok":false,"machine_reason":"not in this state"}`)}

	feed, err := printer.NewFeed(opener{}, devices{}, printer.Options{})
	if err != nil {
		t.Fatalf("feed: %v", err)
	}

	result, err := NewHands(feed, deviceapi.NewClient(session)).
		Command(context.Background(), "abc", "core.command.pause_print")
	if err != nil {
		t.Fatalf("a refusal arrived as a transport error: %v", err)
	}

	if result.OK || result.MachineReason != "not in this state" {
		t.Fatalf("the refusal reads %+v", result)
	}
}

// TestHistoryIsOneCallForEveryPrinter is /jobs: one read for ten lines, because a
// device-by-device read would be one call per printer for a screen nobody asked
// twice about.
func TestHistoryIsOneCallForEveryPrinter(t *testing.T) {
	session := &caller{answer: json.RawMessage(`{"items":[{"id":"j1","outcome":"finished","display_name":"milk-crate"}],"limit":10}`)}

	feed, err := printer.NewFeed(opener{}, devices{}, printer.Options{})
	if err != nil {
		t.Fatalf("feed: %v", err)
	}

	jobs, err := NewHands(feed, deviceapi.NewClient(session)).History(context.Background(), 10)
	if err != nil {
		t.Fatalf("history: %v", err)
	}

	if len(jobs) != 1 || jobs[0].Outcome != "finished" {
		t.Fatalf("the history reads %+v", jobs)
	}

	if session.method != deviceapi.MethodJobHistory {
		t.Fatalf("the call was %q, want %q", session.method, deviceapi.MethodJobHistory)
	}

	var sent deviceapi.JobHistoryParams
	if err := json.Unmarshal(session.params, &sent); err != nil {
		t.Fatalf("the params do not parse: %v", err)
	}

	if sent.ID != "" {
		t.Fatalf("the read names the device %q and should name none", sent.ID)
	}

	if sent.Limit != 10 {
		t.Fatalf("the read asks for %d prints, want 10", sent.Limit)
	}
}

// TestAPrinterThatStopsWhileFinishedIsStillLost is the operator's own test: he stopped a print,
// unplugged the network for two minutes, and heard nothing — then a "reporting again" with no
// absence in front of it, because a printer whose last word is terminal was not allowed to be lost.
//
// A session closing is a fact about the machine being there, not about the print.
func TestAPrinterThatStopsWhileFinishedIsStillLost(t *testing.T) {
	before := map[string]printer.Snapshot{
		"abc": snapshot("abc", true, false, true, printer.StateFinished),
	}

	events := Derive(before, []printer.Snapshot{snapshot("abc", false, true, true, printer.StateFinished)}, time.Now())

	if len(events) != 1 || events[0].Kind != Lost {
		t.Fatalf("a finished printer that dropped produced %+v, want one Lost", events)
	}
}

// TestAFinishedPrinterThatGoesQuietWhileConnectedIsNotLost holds the other half, which is why the
// old rule existed: a connected machine that has nothing to say is idle, not gone.
func TestAFinishedPrinterThatGoesQuietWhileConnectedIsNotLost(t *testing.T) {
	before := map[string]printer.Snapshot{
		"abc": snapshot("abc", true, false, true, printer.StateFinished),
	}

	events := Derive(before, []printer.Snapshot{snapshot("abc", true, true, true, printer.StateFinished)}, time.Now())

	if len(events) != 0 {
		t.Fatalf("an idle finished printer produced %+v, want nothing", events)
	}
}
