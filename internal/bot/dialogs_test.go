package bot

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// askingRecord is one printer stopped on the dialog an MK4 actually sends: an id, a
// code and the buttons, and no words at all.
func askingRecord(id, code, dialogID string, buttons ...string) deviceapi.Device {
	record := deviceRecord(id, "ATTENTION", VerbDialogAction)
	record.State[printer.PathDialogID] = mustJSON(dialogID)
	record.State[printer.PathDialogCode] = mustJSON(code)

	if len(buttons) > 0 {
		record.State[printer.PathDialogButtons] = mustJSON(buttons)
	}

	return record
}

// withAsking puts one printer in the fleet with a dialog on it, and answers its short
// code: what a needs-you notification's buttons carry.
func (h *harness) withAsking(code, dialogID string, buttons ...string) string {
	h.withPrinter("abc", "ATTENTION", VerbDialogAction)
	h.farm.records["abc"] = askingRecord("abc", code, dialogID, buttons...)

	return Code("abc")
}

// answered is what the printer looks like once somebody answered the dialog on its
// own screen: the dialog is gone and the print carries on.
func (h *harness) answered() {
	h.farm.records["abc"] = deviceRecord("abc", "PRINTING", VerbDialogAction)
}

// sheet is the dialog the operator reported: the steel sheet is not on the bed.
func sheet(h *harness) string { return h.withAsking("13109", "dlg-1", "Retry", "Ignore", "Abort") }

// TestADialogPressWithNoQuestionOnThePrinterIsRefused: a notification lives in the
// chat for ever, and by the time a button on it is pressed somebody may have answered
// the machine itself. The press says so and sends nothing.
func TestADialogPressWithNoQuestionOnThePrinterIsRefused(t *testing.T) {
	h := newHarness(t)
	code := sheet(h)

	h.answered()

	if err := h.chat.AskDialog(code + ":1"); err != nil {
		t.Fatalf("the press was not handled: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a press with no dialog sent %v", sent)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "no longer on the printer") {
		t.Fatalf("the press reads %q", text)
	}

	if keys != nil && len(keys.InlineKeyboard) != 0 {
		t.Fatalf("the refused message still offers %+v", keys.InlineKeyboard)
	}
}

// TestADialogPressBeyondTheLiveButtonsIsRefused: the message said three buttons and the
// machine now offers two. The index is the only thing that travelled, so it is held to
// what is up now and never to what it was drawn from.
func TestADialogPressBeyondTheLiveButtonsIsRefused(t *testing.T) {
	h := newHarness(t)
	code := sheet(h)

	if err := h.chat.AskDialog(code + ":7"); err != nil {
		t.Fatalf("the press was not handled: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a press beyond the live buttons sent %v", sent)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "no longer on the printer") {
		t.Fatalf("the press reads %q", text)
	}
}

// TestAnAdminPressingADialogButtonDrawsTheConfirmation is the wiring the other tests
// do not cover: the payload comes off the poll, the toast answers at once, and the
// message becomes the confirmation on the send queue.
func TestAnAdminPressingADialogButtonDrawsTheConfirmation(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	code := sheet(f.held)

	f.runner.pressed(context.Background(), &telegram.CallbackQuery{
		ID:   "press-dialog-ok",
		From: telegram.User{ID: 2, FirstName: "Dana"},
		Message: &telegram.Message{
			MessageID: 5,
			Chat:      telegram.Chat{ID: -100, Type: "group", Title: "the garage"},
		},
		Data: "dq:" + code + ":1",
	})

	text, keys := f.held.shownIn(t, -100)

	if !strings.Contains(text, "Ignore on Hermes MK4?") {
		t.Fatalf("the press drew %q", text)
	}

	if keys == nil || len(keys.InlineKeyboard) == 0 {
		t.Fatal("the confirmation carries no buttons")
	}

	if sent := f.held.farm.sent(); len(sent) != 0 {
		t.Fatalf("drawing the confirmation sent %v", sent)
	}
}

// TestANonAdminPressingADialogButtonIsRefused: answering the machine is an admin's
// decision in this build, re-checked against the store as it stands now.
func TestANonAdminPressingADialogButtonIsRefused(t *testing.T) {
	f := newFixture(t)
	f.auth.Seed(2)

	if err := f.auth.AddMember(3, "Robin", store.RoleMember, 2); err != nil {
		t.Fatalf("add the member: %v", err)
	}

	code := sheet(f.held)

	f.runner.pressed(context.Background(), &telegram.CallbackQuery{
		ID:   "press-dialog",
		From: telegram.User{ID: 3, FirstName: "Robin"},
		Message: &telegram.Message{
			MessageID: 5,
			Chat:      telegram.Chat{ID: -100, Type: "group", Title: "the garage"},
		},
		Data: "dq:" + code + ":1",
	})

	answers := f.held.sender.answered()

	if len(answers) != 1 || !strings.Contains(answers[0].Text, "Only an admin") || !answers[0].ShowAlert {
		t.Fatalf("the refusal reads %+v", answers)
	}

	if sent := f.held.farm.sent(); len(sent) != 0 {
		t.Fatalf("a member's press sent %v", sent)
	}

	if edits := f.held.editsIn(-100); edits != 0 {
		t.Fatalf("a member's press edited the message %d times", edits)
	}
}

// TestADialogPressWithoutTheOperateGrantNamesTheGrant is the same refusal the pause path
// draws: the card, the sentence, and the exact request an administrator has to write.
func TestADialogPressWithoutTheOperateGrantNamesTheGrant(t *testing.T) {
	h := newHarness(t)
	code := sheet(h)

	h.withControl().grant(false)

	if err := h.chat.AskDialog(code + ":1"); err != nil {
		t.Fatalf("the press was not handled: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a press without the grant sent %v", sent)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	for _, want := range []string{
		"An administrator must grant control on this printer",
		"POST /api/v1/grants/device/abc",
		"sink:telegram-printer-farm",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the refusal does not name %q: %q", want, text)
		}
	}
}

// askDialog presses one of the machine's buttons and answers the confirmation's data,
// which is what the second press carries.
func askDialog(t *testing.T, h *harness, code string, index string) string {
	t.Helper()

	if err := h.chat.AskDialog(code + ":" + index); err != nil {
		t.Fatalf("the press was not handled: %v", err)
	}

	_, keys := h.shownIn(t, h.chat.ChatID)
	if keys == nil || len(keys.InlineKeyboard) == 0 || len(keys.InlineKeyboard[0]) == 0 {
		t.Fatalf("the confirmation carries no buttons: %+v", keys)
	}

	return keys.InlineKeyboard[0][0].CallbackData
}

// TestADialogPressDrawsAConfirmationAndSendsNothing: the label is the machine's word
// for a consequence this module cannot see, so the first press asks.
func TestADialogPressDrawsAConfirmationAndSendsNothing(t *testing.T) {
	h := newHarness(t)
	code := sheet(h)

	data := askDialog(t, h, code, "1")

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("drawing the confirmation sent %v", sent)
	}

	if !strings.HasPrefix(data, "dy:"+code+":1:") {
		t.Fatalf("the confirm button carries %q", data)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	for _, want := range []string{"Ignore on Hermes MK4?", "steel sheet", "13109"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the confirmation does not say %q: %q", want, text)
		}
	}

	// One row, two keys. The label travels inside the key that answers, because a
	// machine that offers Abort otherwise puts "Abort" next to "Confirm" — which reads
	// as aborting the print rather than as the button that sends Abort.
	if len(keys.InlineKeyboard) != 1 || len(keys.InlineKeyboard[0]) != 2 {
		t.Fatalf("the confirmation carries %+v", keys.InlineKeyboard)
	}

	if keys.InlineKeyboard[0][0].Text != "Confirm Ignore" {
		t.Fatalf("the first button reads %q", keys.InlineKeyboard[0][0].Text)
	}

	if keys.InlineKeyboard[0][0].CallbackData != data {
		t.Fatalf("Confirm carries %q and the press carried %q", keys.InlineKeyboard[0][0].CallbackData, data)
	}

	if keys.InlineKeyboard[0][1].Text != "Cancel" || keys.InlineKeyboard[0][1].CallbackData != "dn" {
		t.Fatalf("the second button reads %+v", keys.InlineKeyboard[0][1])
	}
}

// TestTheSecondPressSendsTheMachinesButton is the whole of the change: the label and
// the dialog's own id travel as the two arguments the capability declares, and the
// message says what was done.
func TestTheSecondPressSendsTheMachinesButton(t *testing.T) {
	h := newHarness(t)
	code := sheet(h)

	data := askDialog(t, h, code, "1")

	if err := h.chat.ConfirmDialog(strings.TrimPrefix(data, "dy:")); err != nil {
		t.Fatalf("the confirmation was not handled: %v", err)
	}

	sent := h.farm.withArguments()

	if len(sent) != 1 {
		t.Fatalf("%d commands carried arguments, want one: %v", len(sent), h.farm.sent())
	}

	if sent[0].id != "abc" || sent[0].verb != VerbDialogAction {
		t.Fatalf("the command is %q for %q", sent[0].verb, sent[0].id)
	}

	if sent[0].args["button"] != "Ignore" || sent[0].args["dialog_id"] != "dlg-1" {
		t.Fatalf("the command carries %+v", sent[0].args)
	}

	if len(sent[0].args) != 2 {
		t.Fatalf("the command carries %d arguments: %+v", len(sent[0].args), sent[0].args)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Ignore sent to Hermes MK4") {
		t.Fatalf("the outcome reads %q", text)
	}
}

// TestAConfirmationWithAnotherQuestionIsRefused: the machine moved on between the two
// presses — the button at that index is not the one the confirmation was drawn for —
// so nothing is sent and the message says the question changed.
func TestAConfirmationWithAnotherQuestionIsRefused(t *testing.T) {
	h := newHarness(t)
	code := sheet(h)

	data := askDialog(t, h, code, "1")

	// The dialog is answered on the machine and the next question comes up with other
	// words at the same index.
	h.farm.records["abc"] = askingRecord("abc", "13805", "dlg-2", "Change", "Ok", "Abort")

	if err := h.chat.ConfirmDialog(strings.TrimPrefix(data, "dy:")); err != nil {
		t.Fatalf("the confirmation was not handled: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a confirmation for another question sent %v", sent)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "The question changed") {
		t.Fatalf("the refusal reads %q", text)
	}

	if keys == nil || len(keys.InlineKeyboard) == 0 || keys.InlineKeyboard[0][0].Text != "Change" {
		t.Fatalf("the live buttons were not put back: %+v", keys)
	}
}

// TestACancelPutsTheQuestionBack is what Cancel is for: the person pressed the wrong
// key on a notification that carries the machine's buttons, and the buttons come back.
func TestACancelPutsTheQuestionBack(t *testing.T) {
	h := newHarness(t)
	code := sheet(h)

	askDialog(t, h, code, "1")

	if err := h.chat.RestoreDialog(); err != nil {
		t.Fatalf("the cancel was not handled: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a cancel sent %v", sent)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	for _, want := range []string{"Hermes MK4 needs you", "steel sheet", "13109", "Retry"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the restored message does not say %q: %q", want, text)
		}
	}

	if keys == nil || len(keys.InlineKeyboard) == 0 {
		t.Fatal("the restored message carries no buttons")
	}

	row := keys.InlineKeyboard[0]

	if len(row) != 3 || row[0].Text != "Retry" || row[2].Text != "Abort" {
		t.Fatalf("the restored buttons read %+v", row)
	}

	for index, key := range row {
		want := fmt.Sprintf("dq:%s:%d", code, index)
		if key.CallbackData != want {
			t.Fatalf("button %d carries %q, want %q", index, key.CallbackData, want)
		}
	}
}
