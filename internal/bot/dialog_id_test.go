package bot

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
)

// TestANumericDialogIDReachesTheCommand is the bug the operator found on his printer.
//
// /dialog/id is a number — 472729298 on his MK4 — and the command that answers a
// dialog takes it as an integer. Reading the path as text produced nothing, so the
// module sent an empty dialog_id and the host refused the whole command as an
// argument it could not read as its kind. At the printer that is a button that does
// nothing, which is exactly what he saw.
func TestANumericDialogIDReachesTheCommand(t *testing.T) {
	h := newHarness(t)

	h.withPrinter("abc", "ATTENTION", VerbDialogAction)

	record := deviceRecord("abc", "ATTENTION", VerbDialogAction)
	record.State[printer.PathDialogID] = json.RawMessage(`472729298`)
	record.State[printer.PathDialogCode] = json.RawMessage(`"13805"`)
	record.State[printer.PathDialogButtons] = json.RawMessage(`["Change","Ok","Abort"]`)

	h.farm.records["abc"] = record

	data := askDialog(t, h, Code("abc"), "2")

	if err := h.chat.ConfirmDialog(strings.TrimPrefix(data, "dy:")); err != nil {
		t.Fatalf("the confirmation was not handled: %v", err)
	}

	sent := h.farm.withArguments()

	if len(sent) != 1 {
		t.Fatalf("%d commands carried arguments, want one: %v", len(sent), h.farm.sent())
	}

	if sent[0].args["button"] != "Abort" {
		t.Fatalf("the command carries button %q", sent[0].args["button"])
	}

	if sent[0].args["dialog_id"] != "472729298" {
		t.Fatalf("the command carries dialog_id %q, want the number the printer published", sent[0].args["dialog_id"])
	}
}

// TestAQuestionWithNoIDIsNotAnswered: a dialog the printer published no id for cannot
// be answered, because the command needs an integer and an empty one is refused. It is
// refused here, in words, instead of being sent and failing at the printer.
func TestAQuestionWithNoIDIsNotAnswered(t *testing.T) {
	h := newHarness(t)

	h.withPrinter("abc", "ATTENTION", VerbDialogAction)

	record := deviceRecord("abc", "ATTENTION", VerbDialogAction)
	record.State[printer.PathDialogCode] = json.RawMessage(`"13109"`)
	record.State[printer.PathDialogButtons] = json.RawMessage(`["Retry","Ignore","Abort"]`)

	h.farm.records["abc"] = record

	data := askDialog(t, h, Code("abc"), "1")

	if err := h.chat.ConfirmDialog(strings.TrimPrefix(data, "dy:")); err != nil {
		t.Fatalf("the confirmation was not handled: %v", err)
	}

	if sent := h.farm.withArguments(); len(sent) != 0 {
		t.Fatalf("a question with no id was answered anyway: %v", sent)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "cannot be answered from here") {
		t.Fatalf("the refusal reads %q", text)
	}
}
