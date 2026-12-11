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

// anyText reports whether one phrase landed anywhere in what a chat has been shown.
//
// A confirmation is one message and the answer to pressing it is an edit of that
// message, so a sentence a person reads is a sentence in the chat rather than a
// sentence at one index.
func anyText(texts []string, phrase string) bool {
	for _, text := range texts {
		if strings.Contains(text, phrase) {
			return true
		}
	}

	return false
}

// pendingNonce answers the nonce the newest confirmation carries, which is what a
// confirm button is pressed with.
func pendingNonce(t *testing.T, h *harness) string {
	t.Helper()

	held := h.store.Doc().Confirmations
	if len(held) == 0 {
		t.Fatalf("no confirmation was minted")
	}

	return held[len(held)-1].Nonce
}

// TestPauseAsksBeforeItActs is the review finding: pause and resume used to move a
// machine on one tap. In a group that is one person's finger changing what everybody
// is watching.
func TestPauseAsksBeforeItActs(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("asking to pause sent %v", sent)
	}

	held := h.store.Doc().Confirmations
	if len(held) != 1 || held[0].Verb != VerbPause {
		t.Fatalf("the confirmation reads %+v", held)
	}

	if held[0].UserID != h.chat.User.ID {
		t.Fatalf("the confirmation is bound to user %d, not the person who asked (%d)",
			held[0].UserID, h.chat.User.ID)
	}
}

// TestAConfirmationIsOnePersonsDecision: the button is visible to the whole group, so
// the press is answered against who asked and not against who tapped it.
func TestAConfirmationIsOnePersonsDecision(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.farm.jobs["abc"] = jobsWith("job-1")

	if err := h.chat.AskStop(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	nonce := pendingNonce(t, h)
	h.chat.User.ID++

	if err := h.chat.ConfirmVerb(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("somebody else's confirmation sent %v", sent)
	}

	if texts := h.sender.texts(); !anyText(texts, "asked for by somebody else") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestAPauseConfirmationIsOnePersonsDecision is the same rule on the verb that only
// just started asking: the shared press answers against who asked, whichever verb
// the nonce was minted for.
func TestAPauseConfirmationIsOnePersonsDecision(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	nonce := pendingNonce(t, h)
	h.chat.User.ID++

	if err := h.chat.ConfirmVerb(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("somebody else's pause confirmation sent %v", sent)
	}

	if texts := h.sender.texts(); !anyText(texts, "asked for by somebody else") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestPauseIsSentOnlyWhenThePrinterAcceptsIt is the whole of a pause: the ask draws
// a confirmation and sends nothing, the press sends the verb, and the card is
// repainted with what happened.
func TestPauseIsSentOnlyWhenThePrinterAcceptsIt(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	// The ask is read one, the press is read two, and the printer takes the pause
	// on read three — which is what makes the sentence the chat reads a confirmed
	// one rather than a hopeful one.
	h.acknowledges("abc", 2, "PAUSED", resumeCaps...)

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("asking to pause sent %v", sent)
	}

	if err := h.chat.ConfirmVerb(pendingNonce(t, h)); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	sent := h.farm.sent()

	if len(sent) != 1 || sent[0] != "abc "+VerbPause {
		t.Fatalf("the printer was sent %v, want one pause", sent)
	}

	if texts := h.sender.texts(); !anyText(texts, "Pause sent.") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestPauseIsRefusedInAStateThatDoesNotAcceptIt is the guard doing its job: the
// button is not offered, and a press that arrives anyway is refused with the reason
// rather than sent to a printer that would reject it.
func TestPauseIsRefusedInAStateThatDoesNotAcceptIt(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "IDLE", pauseCaps...)

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("an idle printer was sent %v", sent)
	}

	if texts := h.sender.texts(); !anyText(texts, "There is nothing to pause") {
		t.Fatalf("the chat reads %v", texts)
	}

	// Nothing was minted either: a state that refuses the verb never reaches the
	// confirmation, so there is no button to press.
	if held := h.store.Doc().Confirmations; len(held) != 0 {
		t.Fatalf("a refused pause minted %d confirmations", len(held))
	}
}

// TestAVerbThePrinterDoesNotDeclareIsRefused is the other half of the gate: the
// capability set is per device and per epoch, so it is read rather than assumed.
func TestAVerbThePrinterDoesNotDeclareIsRefused(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", VerbStop)

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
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

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}
	if err := h.chat.ConfirmVerb(pendingNonce(t, h)); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if texts := h.sender.texts(); !anyText(texts, "not in this state") {
		t.Fatalf("the chat reads %v", texts)
	}
}

// TestARecordReadFailureKeepsTheHostsWordsOutOfTheChat is the other half of the
// review's finding: a host error is the operator's to read in the log, and a chat is
// not the place for a transport fault's own sentence.
func TestARecordReadFailureKeepsTheHostsWordsOutOfTheChat(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	// A record the farm cannot answer, which is what a session that has gone away
	// looks like to this package.
	delete(h.farm.records, "abc")

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	texts := h.sender.texts()
	if !anyText(texts, "The printer's record could not be read") {
		t.Fatalf("the chat reads %v", texts)
	}

	for _, leaked := range []string{"context canceled", "canceled"} {
		if anyText(texts, leaked) {
			t.Fatalf("the host's own words reached the chat (%s): %v", leaked, texts)
		}
	}
}

// TestAConfirmationForAVerbThisBotDoesNotSendIsRefused is the whitelist: a nonce the
// module minted can only ever carry a verb the card offers, so one carrying anything
// else is a press this release does not honour.
func TestAConfirmationForAVerbThisBotDoesNotSendIsRefused(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	nonce := h.confirm(store.Confirmation{
		ChatID:   h.chat.ChatID,
		UserID:   h.chat.User.ID,
		DeviceID: "abc",
		Verb:     "core.command.firmware_update",
		IssuedAt: h.now,
	})

	if err := h.chat.ConfirmVerb(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a verb this bot never sends was sent: %v", sent)
	}

	if texts := h.sender.texts(); !anyText(texts, "not for a command this bot sends") {
		t.Fatalf("the chat reads %v", texts)
	}

	if _, known := h.store.Doc().ConfirmationByNonce(nonce); known {
		t.Fatal("the nonce survived a press this release refuses")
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

	if err := h.chat.ConfirmVerb(nonce); err != nil {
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

	if err := h.chat.ConfirmVerb(nonce); err != nil {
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

	if err := h.chat.ConfirmVerb(nonce); err != nil {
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

	if err := h.chat.ConfirmVerb("nosuchno"); err != nil {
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

	if err := h.chat.ConfirmVerb(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	sent := h.farm.sent()

	if len(sent) != 1 || sent[0] != "abc "+VerbStop {
		t.Fatalf("the printer was sent %v, want one stop", sent)
	}

	if _, known := h.store.Doc().ConfirmationByNonce(nonce); known {
		t.Fatal("the nonce survived the stop it confirmed")
	}

	if err := h.chat.ConfirmVerb(nonce); err != nil {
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

	if err := h.chat.ConfirmVerb(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a finished printer was sent %v", sent)
	}

	// The sentence is the press's, and it names the verb that was refused: this is a
	// stop, and the printer no longer accepts a stop.
	if texts := h.sender.texts(); !anyText(texts, "Nothing was sent") || !anyText(texts, "stop_print") {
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

	// The printer catches up two reads after the verb: the ask is read one, the
	// press is read two and still says PRINTING — so the verb is judged against a
	// printer that is printing — and the read after the verb says PAUSED.
	h.acknowledges("abc", 3, "PAUSED", resumeCaps...)

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if err := h.chat.ConfirmVerb(pendingNonce(t, h)); err != nil {
		t.Fatalf("confirm: %v", err)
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

// TestAVerbThePrinterHasNotAcknowledgedNamesTheWordItIsStillSaying is the wording the
// operator asked for after a stop of his sat on PRINTING for minutes: the card named
// this module's doubt ("has not confirmed it yet") about an act the host had taken,
// when the fact was the printer's own word and the fault was the printer's.
//
// The wait is five seconds now, so this test also holds the ceiling: the host gives a
// call into this module ten, and a card that took longer would hold up the chat.
func TestAVerbThePrinterHasNotAcknowledgedNamesTheWordItIsStillSaying(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	started := time.Now()

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if err := h.chat.ConfirmVerb(pendingNonce(t, h)); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if waited := time.Since(started); waited > 8*time.Second {
		t.Fatalf("the card waited %s for a printer that never answered", waited)
	}

	if sent := h.farm.sent(); len(sent) != 1 {
		t.Fatalf("the printer was sent %v, want one pause", sent)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Pause sent · the printer still says PRINTING") {
		t.Fatalf("the card does not name the word the printer is reporting:\n%s", text)
	}

	if strings.Contains(text, "not confirmed") {
		t.Fatalf("the card blames this module for what the printer is doing:\n%s", text)
	}

	if !strings.Contains(text, "printing") || !contains(labels(keys), "Pause") {
		t.Fatalf("the card was not drawn from the state the printer is still in:\n%s\n%v", text, labels(keys))
	}

	// The command has not landed, so the card says what it is waiting for.
	if !strings.Contains(text, "waiting for Hermes MK4 to pause…") {
		t.Fatalf("the card does not say what is outstanding:\n%s", text)
	}
}

// TestAStopThatIsNotAcknowledgedNamesPrintingAndKeepsTheCost is the same rule on the
// destructive verb, where claiming an outcome nobody confirmed is worst — and where
// the cost has to survive the rewording, because the print on the bed is gone whether
// or not the machine has noticed.
func TestAStopThatIsNotAcknowledgedNamesPrintingAndKeepsTheCost(t *testing.T) {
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

	if err := h.chat.ConfirmVerb(nonce); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 1 {
		t.Fatalf("the printer was sent %v, want one stop", sent)
	}

	text, _ := h.shownIn(t, h.chat.ChatID)

	if !strings.Contains(text, "Stop sent · the printer still says PRINTING. The print on the bed is lost.") {
		t.Fatalf("the card does not name the printer's own word and the cost:\n%s", text)
	}

	if strings.Contains(text, "not confirmed") {
		t.Fatalf("the card blames this module for what the printer is doing:\n%s", text)
	}
}

// TestAVerbThePrinterIgnoredOffersAWayOut is the operator's report: he pressed Resume twice, the
// host accepted both, and the printer stayed paused with nothing on the card but Stop. A verb this
// module sent, accepted, and never acted on is a wedged machine seen from the other side.
func TestAVerbThePrinterIgnoredOffersAWayOut(t *testing.T) {
	h := newHarness(t)
	h.withControl()

	h.withPrinter("abc", "PAUSED", pauseCaps...)

	now := time.Now().UTC()
	h.chat.Outstanding.Note("abc", VerbResume, "PAUSED", now.Add(-WedgeWindow-time.Minute))

	snapshot := h.chat.Farm.Snapshots()[0]

	if facts := h.chat.Outstanding.Facts(snapshot, now); !facts.Stuck {
		t.Fatalf("a printer that accepted resume and stayed paused does not look stuck: %+v", facts)
	}

	// And a printer that was just told something is not stuck yet.
	fresh := newHarness(t)
	fresh.withControl()

	fresh.withPrinter("abc", "PAUSED", pauseCaps...)
	fresh.chat.Outstanding.Note("abc", VerbResume, "PAUSED", now)

	if facts := fresh.chat.Outstanding.Facts(fresh.chat.Farm.Snapshots()[0], now); facts.Stuck {
		t.Fatalf("a press sent a moment ago already looks wedged: %+v", facts)
	}
}
