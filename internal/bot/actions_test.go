package bot

import (
	"strings"
	"testing"
	"time"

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

	// The printer takes the pause and says so on its next read, which is what
	// makes the sentence the chat reads a confirmed one.
	h.acknowledges("abc", 1, "PAUSED", resumeCaps...)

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

// TestTheCardFlipsAsSoonAsThePrinterAcknowledges is the second defect: the host
// accepted the pause, and the card was drawn from a read taken before the printer
// had caught up — so it still said PRINTING with [Pause], and the operator had to
// press the stale button before [Resume] appeared.
func TestTheCardFlipsAsSoonAsThePrinterAcknowledges(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	// The printer catches up one read after the verb: the first read is the one
	// the verb is judged against, the second still says PRINTING, and the third
	// says PAUSED.
	h.acknowledges("abc", 2, "PAUSED", resumeCaps...)

	if err := h.chat.Pause(Code("abc")); err != nil {
		t.Fatalf("pause: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 1 {
		t.Fatalf("the printer was sent %v, want one pause", sent)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "paused") {
		t.Fatalf("the card was not drawn from the state the printer reached:\n%s", text)
	}

	if !contains(labels(keys), "Resume") {
		t.Fatalf("a paused printer offers %v, not Resume", labels(keys))
	}

	if contains(labels(keys), "Pause") {
		t.Fatalf("the card still offers the verb it just sent: %v", labels(keys))
	}

	if !strings.Contains(text, "Pause sent.") {
		t.Fatalf("the card does not say what was sent:\n%s", text)
	}
}

// TestAVerbThePrinterHasNotAcknowledgedIsNotCalledDone is the other half: the host
// accepted it and the printer is still reporting the state it was in, so the card
// says that rather than claiming a pause that nothing has confirmed.
func TestAVerbThePrinterHasNotAcknowledgedIsNotCalledDone(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	started := time.Now()

	if err := h.chat.Pause(Code("abc")); err != nil {
		t.Fatalf("pause: %v", err)
	}

	// The wait is bounded and short: four reads a third of a second apart, well
	// inside the ten seconds the host gives a call into this module.
	if waited := time.Since(started); waited > 3*time.Second {
		t.Fatalf("the card waited %s for a printer that never answered", waited)
	}

	if sent := h.farm.sent(); len(sent) != 1 {
		t.Fatalf("the printer was sent %v, want one pause", sent)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Pause was sent, but the printer has not confirmed it yet.") {
		t.Fatalf("the card claims more than the printer said:\n%s", text)
	}

	if strings.Contains(text, "Pause sent.") && !strings.Contains(text, "not confirmed") {
		t.Fatalf("the card says the pause happened:\n%s", text)
	}

	if !strings.Contains(text, "printing") || !contains(labels(keys), "Pause") {
		t.Fatalf("the card was not drawn from the state the printer is still in:\n%s\n%v", text, labels(keys))
	}
}

// TestAStopThatIsNotAcknowledgedSaysSoToo is the same rule on the destructive
// verb, where claiming an outcome nobody confirmed is worst.
func TestAStopThatIsNotAcknowledgedSaysSoToo(t *testing.T) {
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

	if sent := h.farm.sent(); len(sent) != 1 {
		t.Fatalf("the printer was sent %v, want one stop", sent)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Stop was sent, but the printer has not confirmed it yet") {
		t.Fatalf("the card claims the print is stopped when nothing said so:\n%s", text)
	}
}
