package bot

import (
	"strings"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// The verbs a printer declares and its state accepts, as the host would answer
// them. The pairs here are the measured ones: pause in PRINTING, resume in PAUSED,
// stop in PRINTING, PAUSED and ATTENTION.
var (
	pauseCaps  = []string{VerbPause, VerbStop}
	resumeCaps = []string{VerbResume, VerbStop}
)

// TestPauseIsSentOnlyWhenThePrinterAcceptsIt is the first tap: the guard says yes,
// the verb is sent, and the card is repainted with what happened.
func TestPauseIsSentOnlyWhenThePrinterAcceptsIt(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := h.chat.Pause(Code("abc")); err != nil {
		t.Fatalf("pause: %v", err)
	}

	sent := h.farm.sent()

	if len(sent) != 1 || sent[0] != "abc "+VerbPause {
		t.Fatalf("the printer was sent %v, want one pause", sent)
	}

	if texts := h.sender.texts(); len(texts) == 0 || !strings.Contains(texts[0], "Pause sent.") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestPauseIsRefusedInAStateThatDoesNotAcceptIt is the guard doing its job: the
// button is not offered, and a press that arrives anyway is refused with the reason
// rather than sent to a printer that would reject it.
func TestPauseIsRefusedInAStateThatDoesNotAcceptIt(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "IDLE", pauseCaps...)

	if err := h.chat.Pause(Code("abc")); err != nil {
		t.Fatalf("pause: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("an idle printer was sent %v", sent)
	}

	if texts := h.sender.texts(); len(texts) == 0 || !strings.Contains(texts[0], "Nothing was sent") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestAVerbThePrinterDoesNotDeclareIsRefused is the other half of the gate: the
// capability set is per device and per epoch, so it is read rather than assumed.
func TestAVerbThePrinterDoesNotDeclareIsRefused(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", VerbStop)

	if err := h.chat.Pause(Code("abc")); err != nil {
		t.Fatalf("pause: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a printer that does not declare pause was sent %v", sent)
	}

	if texts := h.sender.texts(); len(texts) == 0 || !strings.Contains(texts[0], "does not declare pause_print") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestARefusalFromThePrinterIsShown keeps the machine's own words: a result that is
// not OK is an answer, and the sentence a person reads is the printer's.
func TestARefusalFromThePrinterIsShown(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	h.farm.commandResult = deviceapiResult(false, "not in this state")

	if err := h.chat.Pause(Code("abc")); err != nil {
		t.Fatalf("pause: %v", err)
	}

	if texts := h.sender.texts(); len(texts) == 0 || !strings.Contains(texts[0], "not in this state") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestAConfirmationIsMintedWithTheJobOnTheBed is what the nonce is for: it is
// minted against the print the printer is running at this moment.
func TestAConfirmationIsMintedWithTheJobOnTheBed(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.farm.jobs["abc"] = jobsWith("job-1")

	if err := h.chat.AskStop(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	doc := h.store.Doc()

	if len(doc.Confirmations) != 1 {
		t.Fatalf("%d confirmations were minted, want 1", len(doc.Confirmations))
	}

	held := doc.Confirmations[0]

	if held.JobID != "job-1" || held.DeviceID != "abc" || held.ChatID != h.chat.ChatID {
		t.Fatalf("the confirmation reads %+v", held)
	}

	texts := h.sender.texts()

	if len(texts) == 0 || !strings.Contains(texts[0], "Stop the print on") {
		t.Fatalf("the confirmation screen reads %v", texts)
	}

	if !strings.Contains(texts[0], "47% done") || !strings.Contains(texts[0], "1h 12m left") {
		t.Fatalf("the confirmation does not name the cost: %q", texts[0])
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("asking to stop sent %v on its own", sent)
	}
}

// TestAnExpiredConfirmationIsRefused is the TTL: callback_data survives for ever in
// a chat's history, and a Stop button from last week must not stop this week's
// print.
func TestAnExpiredConfirmationIsRefused(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.farm.jobs["abc"] = jobsWith("job-1")

	nonce := h.confirm(store.Confirmation{
		ChatID:   h.chat.ChatID,
		UserID:   h.chat.User.ID,
		DeviceID: "abc",
		JobID:    "job-1",
		Verb:     VerbStop,
		IssuedAt: h.now.Add(-2 * store.ConfirmationTTL),
	})

	if err := h.chat.ConfirmStop(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("an expired confirmation sent %v", sent)
	}

	if texts := h.sender.texts(); len(texts) == 0 || !strings.Contains(texts[0], "expired") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestAConfirmationForAnotherPrintIsRefused is the job check: the printer is running
// something else now, and the button was drawn for a print that is over.
func TestAConfirmationForAnotherPrintIsRefused(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.farm.jobs["abc"] = jobsWith("job-2")

	nonce := h.confirm(store.Confirmation{
		ChatID:   h.chat.ChatID,
		UserID:   h.chat.User.ID,
		DeviceID: "abc",
		JobID:    "job-1",
		Verb:     VerbStop,
		IssuedAt: h.now,
	})

	if err := h.chat.ConfirmStop(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a confirmation for another print sent %v", sent)
	}

	if texts := h.sender.texts(); len(texts) == 0 || !strings.Contains(texts[0], "not running the print") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestAConfirmationMintedForAnotherChatIsRefused is the chat check: a nonce is one
// chat's, and a press from somewhere else is refused and logged.
func TestAConfirmationMintedForAnotherChatIsRefused(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.farm.jobs["abc"] = jobsWith("job-1")

	nonce := h.confirm(store.Confirmation{
		ChatID:   -999,
		UserID:   h.chat.User.ID,
		DeviceID: "abc",
		JobID:    "job-1",
		Verb:     VerbStop,
		IssuedAt: h.now,
	})

	if err := h.chat.ConfirmStop(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a confirmation from another chat sent %v", sent)
	}

	if texts := h.sender.texts(); len(texts) == 0 || !strings.Contains(texts[0], "another chat") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestAnUnknownNonceIsRefused is the last of the four: a payload this module never
// minted is a button from a message it no longer stands behind.
func TestAnUnknownNonceIsRefused(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.farm.jobs["abc"] = jobsWith("job-1")

	if err := h.chat.ConfirmStop("nosuchno"); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("an unknown nonce sent %v", sent)
	}

	if texts := h.sender.texts(); len(texts) == 0 || !strings.Contains(texts[0], "no longer one this bot") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestAConfirmedStopIsSentOnceAndTheNonceDies is the happy path, and the one-use
// rule with it: a second press of the same button finds nothing to stop.
func TestAConfirmedStopIsSentOnceAndTheNonceDies(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.farm.jobs["abc"] = jobsWith("job-1")

	nonce := h.confirm(store.Confirmation{
		ChatID:   h.chat.ChatID,
		UserID:   h.chat.User.ID,
		DeviceID: "abc",
		JobID:    "job-1",
		Verb:     VerbStop,
		IssuedAt: h.now,
	})

	if err := h.chat.ConfirmStop(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	sent := h.farm.sent()

	if len(sent) != 1 || sent[0] != "abc "+VerbStop {
		t.Fatalf("the printer was sent %v, want one stop", sent)
	}

	if _, known := h.store.Doc().ConfirmationByNonce(nonce); known {
		t.Fatal("the nonce survived the stop it confirmed")
	}

	if err := h.chat.ConfirmStop(nonce); err != nil {
		t.Fatalf("the second press: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 1 {
		t.Fatalf("a used nonce sent a second stop: %v", sent)
	}
}

// TestAStopIsRecheckedAgainstLiveState is the re-check decision 8 asks for: the
// verb is judged against the printer's state at the moment of the press, not the one
// that drew the card.
func TestAStopIsRecheckedAgainstLiveState(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.farm.jobs["abc"] = jobsWith("job-1")

	nonce := h.confirm(store.Confirmation{
		ChatID:   h.chat.ChatID,
		UserID:   h.chat.User.ID,
		DeviceID: "abc",
		JobID:    "job-1",
		Verb:     VerbStop,
		IssuedAt: h.now,
	})

	// The print ended between the confirmation and the press.
	h.farm.records["abc"] = deviceRecord("abc", "FINISHED", pauseCaps...)

	if err := h.chat.ConfirmStop(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a finished printer was sent %v", sent)
	}

	if texts := h.sender.texts(); len(texts) == 0 || !strings.Contains(texts[0], "Nothing was sent") {
		t.Fatalf("the chat reads %v", texts)
	}
}
