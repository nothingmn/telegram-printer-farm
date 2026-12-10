package printer

import (
	"encoding/json"
	"testing"
	"time"
)

// TestTheDialogComesOutOfTheStateTreeAsTheMachineSentIt: on an MK4 the attention state
// carries a code and the buttons and no words at all, and that is exactly what the
// snapshot has to hand a caller.
func TestTheDialogComesOutOfTheStateTreeAsTheMachineSentIt(t *testing.T) {
	record := Record{
		ID:        "d1",
		Connected: true,
		State: map[string]json.RawMessage{
			PathState:         json.RawMessage(`"ATTENTION"`),
			PathDialogCode:    json.RawMessage(`"13109"`),
			PathDialogButtons: json.RawMessage(`["Retry","Ignore","Abort"]`),
		},
	}

	state, err := Apply(State{}, record, nil, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	dialogue := state.Snapshot(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)).Dialogue

	if dialogue.Code != "13109" {
		t.Fatalf("the code is %q, want 13109", dialogue.Code)
	}

	if len(dialogue.Buttons) != 3 || dialogue.Buttons[0] != "Retry" {
		t.Fatalf("the buttons are %v", dialogue.Buttons)
	}

	if !dialogue.AsksAnything() {
		t.Fatal("a dialog with a code and buttons is not asking anything")
	}

	if dialogue.Words() != "" {
		t.Fatalf("the machine said %q, which it did not", dialogue.Words())
	}
}

// TestAFirmwareThatSaysWhatItWantsIsCarried, for the models that do send words.
func TestAFirmwareThatSaysWhatItWantsIsCarried(t *testing.T) {
	record := Record{
		ID:        "d1",
		Connected: true,
		State: map[string]json.RawMessage{
			PathDialogCode:  json.RawMessage(`"13805"`),
			PathDialogTitle: json.RawMessage(`"Warning"`),
			PathDialogText:  json.RawMessage(`"A filament specified in the G-code is\neither not loaded or wrong type."`),
		},
	}

	state, err := Apply(State{}, record, nil, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	dialogue := state.Snapshot(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)).Dialogue

	if dialogue.Words() != "Warning" {
		t.Fatalf("the title is %q", dialogue.Words())
	}

	if dialogue.Text == "" {
		t.Fatal("the body was dropped")
	}

	if dialogue.Text != "A filament specified in the G-code is\neither not loaded or wrong type." {
		t.Fatalf("the body was rewritten: %q", dialogue.Text)
	}
}

// TestADialogThatClearsStopsAsking is what the board relies on: the state after the
// person answered.
func TestADialogThatClearsStopsAsking(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	asking := Record{
		ID:        "d1",
		Connected: true,
		State: map[string]json.RawMessage{
			PathState:      json.RawMessage(`"ATTENTION"`),
			PathDialogCode: json.RawMessage(`"13109"`),
		},
	}

	state, err := Apply(State{}, asking, nil, at)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	if !state.Snapshot(at).Dialogue.AsksAnything() {
		t.Fatal("the printer is not asking anything")
	}

	cleared := Record{
		ID:        "d1",
		Connected: true,
		State: map[string]json.RawMessage{
			PathState:      json.RawMessage(`"PRINTING"`),
			PathDialogCode: json.RawMessage(`null`),
		},
	}

	after, err := Apply(state, cleared, nil, at.Add(time.Second))
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	if after.Snapshot(at.Add(time.Second)).Dialogue.AsksAnything() {
		t.Fatalf("the dialog survived being cleared: %+v", after.Snapshot(at.Add(time.Second)).Dialogue)
	}
}
