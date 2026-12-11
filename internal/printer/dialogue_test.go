package printer

import (
	"encoding/json"
	"strings"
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

	if dialogue.Text != "A filament specified in the G-code is either not loaded or wrong type." {
		t.Fatalf("the body is %q, want the machine's own sentence on one line", dialogue.Text)
	}
}

// TestWhateverADeviceSaysAsADialogIsOneBoundedLine is the review finding: a dialog is
// the machine's own strings, and nothing in a state tree bounds them. A firmware bug, a
// debug build or a printer this module was never tested against can publish a body of a
// kilobyte and button labels with newlines in them, and every one of those characters
// would end up in a chat message, a Telegram key or a log line.
func TestWhateverADeviceSaysAsADialogIsOneBoundedLine(t *testing.T) {
	long := strings.Repeat("warning: the sheet is not where the printer expects it\n", 40)
	label := strings.Repeat("Ignore\nand carry on with ", 20)

	state := map[string]json.RawMessage{
		PathState:         json.RawMessage(`"ATTENTION"`),
		PathDialogID:      json.RawMessage(`472729298`),
		PathDialogCode:    json.RawMessage(`"13109` + strings.Repeat("9", 60) + `"`),
		PathDialogTitle:   json.RawMessage(`"` + strings.ReplaceAll(long, "\n", `\n`) + `"`),
		PathDialogText:    json.RawMessage(`"` + strings.ReplaceAll(long, "\n", `\n`) + `"`),
		PathDialogButtons: json.RawMessage(`["` + strings.ReplaceAll(label, "\n", `\n`) + `","Abort"]`),
	}

	got := DialogueOf(state)

	held := map[string]string{
		"code":  got.Code,
		"title": got.Title,
		"text":  got.Text,
		"words": got.Words(),
	}
	caps := map[string]int{
		"code":  maxDialogCode,
		"title": maxDialogTitle,
		"text":  maxDialogText,
		"words": maxDialogTitle,
	}

	for field, value := range held {
		if strings.ContainsAny(value, "\n\r	") {
			t.Fatalf("the %s is %q, which is not one line", field, value)
		}

		if runes := len([]rune(value)); runes > caps[field] {
			t.Fatalf("the %s is %d runes, past the %d a message holds", field, runes, caps[field])
		}
	}

	if len(got.Buttons) != 2 {
		t.Fatalf("the buttons are %v", got.Buttons)
	}

	for _, label := range got.Buttons {
		if strings.ContainsAny(label, "\n\r	") {
			t.Fatalf("the button label %q is not one line", label)
		}

		if runes := len([]rune(label)); runes > maxDialogButton {
			t.Fatalf("the button label is %d runes, past the %d a key holds", runes, maxDialogButton)
		}
	}

	// The id is the machine's number and an answer carries it back, so it is the one
	// field that must survive exactly as published.
	if got.ID != "472729298" {
		t.Fatalf("the dialog id is %q, want the number the machine issued", got.ID)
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

// TestAPrinterGoneSinceBeforeTheProcessStartedKeepsItsAge is the operator's alignment
// check: the host said the printer left at 00:36, and the module — restarted at 17:17 —
// reported "last heard 7m ago", because the reducer dated the printer from the moment it
// started reading. A seeded state is what stops a restart from inventing freshness.
func TestAPrinterGoneSinceBeforeTheProcessStartedKeepsItsAge(t *testing.T) {
	left := time.Date(2026, 12, 11, 0, 36, 18, 0, time.UTC)
	opened := left.Add(17 * time.Hour)

	record := Record{
		ID:        "d1",
		Name:      "Hermes MK4",
		Connected: false,
		State: map[string]json.RawMessage{
			PathState: json.RawMessage(`"IDLE"`),
		},
	}

	state, err := Apply(HeardSince(left), record, nil, opened)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	snapshot := state.Snapshot(opened)

	if snapshot.Age < 16*time.Hour {
		t.Fatalf("a printer that left at %s reads as quiet for %s", left.Format(time.RFC3339), snapshot.Age)
	}

	if !snapshot.Stale {
		t.Fatal("a printer absent for seventeen hours is not stale")
	}

	// Without the seed the same reading would be dated from the process, which is the
	// bug this exists to hold shut.
	fresh, err := Apply(State{}, record, nil, opened)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	if age := fresh.Snapshot(opened).Age; age != 0 {
		t.Fatalf("a state dated from the process reads as %s quiet, want 0", age)
	}
}

// TestAQuestionThatIsAnsweredStopsBeingAsked is the operator's report on a print he had just started:
// the card still said the filament did not match. The host's record carries the whole tree, and a
// dialog that closes simply leaves it; merging kept the last copy for ever, so the card went on asking
// a question the machine had stopped asking.
func TestAQuestionThatIsAnsweredStopsBeingAsked(t *testing.T) {
	asking := Record{
		ID:        "d1",
		Name:      "Hermes MK4",
		Connected: true,
		State: map[string]json.RawMessage{
			PathState:         json.RawMessage(`"ATTENTION"`),
			PathDialogID:      json.RawMessage(`1338403021`),
			PathDialogCode:    json.RawMessage(`"13805"`),
			PathDialogButtons: json.RawMessage(`["Change","Ok","Abort"]`),
		},
	}

	at := time.Date(2026, 12, 11, 18, 30, 0, 0, time.UTC)

	state, err := Apply(State{}, asking, nil, at)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	if !state.Snapshot(at).Dialogue.AsksAnything() {
		t.Fatal("a dialog with a code and buttons is not asking anything")
	}

	// The person answered and the print started: the record now carries no dialog at all.
	printing := Record{
		ID:        "d1",
		Name:      "Hermes MK4",
		Connected: true,
		State: map[string]json.RawMessage{
			PathState: json.RawMessage(`"PRINTING"`),
		},
	}

	next, err := state.WithRecord(printing, at.Add(time.Minute))
	if err != nil {
		t.Fatalf("record: %v", err)
	}

	snapshot := next.Snapshot(at.Add(time.Minute))

	if snapshot.Dialogue.AsksAnything() {
		t.Fatalf("the machine answered, and the module still asks %+v", snapshot.Dialogue)
	}

	if snapshot.Dialogue.Code != "" {
		t.Fatalf("the answered code %q is still held", snapshot.Dialogue.Code)
	}
}
