package bot

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
)

// dialogSnapshot is a printer stopped on the dialog an MK4 actually sends: a code and
// the buttons, and no title or text at all.
func dialogSnapshot(code string, buttons ...string) printer.Snapshot {
	tree := map[string]json.RawMessage{
		printer.PathState: mustJSON("ATTENTION"),
	}

	if code != "" {
		tree[printer.PathDialogCode] = mustJSON(code)
	}

	if len(buttons) > 0 {
		tree[printer.PathDialogButtons] = mustJSON(buttons)
	}

	return printer.Snapshot{
		ID:       "07e893bb",
		Name:     "Hermes MK4",
		State:    printer.Reading[string]{Value: "ATTENTION", Known: true},
		Issues:   []printer.Issue{{Reason: reasonAwaitingOperator, Severity: "error"}},
		Dialogue: printer.Dialogue{Code: code, Buttons: buttons},
		Tree:     tree,
	}
}

func mustJSON(value any) json.RawMessage {
	held, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}

	return held
}

// TestTheBoardSaysWhatTheSheetCodeMeans is the operator's own report, read from the
// board: a printer that cannot see the steel sheet used to read "a dialog is waiting on
// the machine", which is true and useless from a phone.
func TestTheBoardSaysWhatTheSheetCodeMeans(t *testing.T) {
	line := needsLine(dialogSnapshot("13109", "Retry", "Ignore", "Abort"), nil)

	for _, want := range []string{"Hermes MK4", "steel sheet", "13109", "Retry", "Ignore", "Abort"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the line does not mention %q: %q", want, line)
		}
	}
}

// TestTheBoardSaysWhatTheFilamentCodeMeans is the other half of the report: a print
// started with a filament the G-code did not ask for.
func TestTheBoardSaysWhatTheFilamentCodeMeans(t *testing.T) {
	line := needsLine(dialogSnapshot("13805", "OK", "Abort"), nil)

	if !strings.Contains(line, "filament") {
		t.Fatalf("the line does not say it is about filament: %q", line)
	}

	if !strings.Contains(line, "13805") {
		t.Fatalf("the line does not carry the code: %q", line)
	}
}

// TestACodeNobodyKnowsReadsAsACodeAndALink: the printer's vocabulary is larger than this
// module's table, and a number with an article is still something a person can use.
func TestACodeNobodyKnowsReadsAsACodeAndALink(t *testing.T) {
	line := needsLine(dialogSnapshot("13999"), nil)

	if !strings.Contains(line, "13999") {
		t.Fatalf("the line lost the code: %q", line)
	}

	if !strings.Contains(line, "help.prusa3d.com/en/13999") {
		t.Fatalf("the line lost the article: %q", line)
	}
}

// TestAMachineThatSaysNothingStillReadsAsADialog is the behaviour that existed before
// codes were read, and it must not regress into an empty line.
func TestAMachineThatSaysNothingStillReadsAsADialog(t *testing.T) {
	line := needsLine(printer.Snapshot{
		ID:     "07e893bb",
		Name:   "Hermes MK4",
		Issues: []printer.Issue{{Reason: reasonAwaitingOperator, Severity: "error"}},
	}, nil)

	if !strings.Contains(strings.ToLower(line), "dialog") {
		t.Fatalf("a silent dialog reads %q", line)
	}
}
