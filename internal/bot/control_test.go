package bot

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// The refusal the live install answered when a [Pause] was pressed on a printer a
// module was only granted reading on. It is the host's own words, and the string
// the bot acts on.
const accessDenied = "core.auth/ACCESS_DENIED: the caller reads this printer and does not " +
	"hold the class this operation takes"

// TestAPrinterThisModuleMayNotOperateOffersNoVerbs is the third defect: installing
// a module grants reading, so the platform refuses every verb on a printer an
// administrator has not written the grant for — and the bot used to draw the
// button anyway and let somebody discover it by pressing it.
func TestAPrinterThisModuleMayNotOperateOffersNoVerbs(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	host := h.withControl()
	host.grant(false)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	t.Logf("the card of an uncontrollable printer reads:\n%s\nkeys: %v", text, labels(keys))

	for _, unwanted := range []string{"Pause", "Resume", "Stop"} {
		if contains(labels(keys), unwanted) {
			t.Fatalf("a printer this module may not operate offers %q: %v", unwanted, labels(keys))
		}
	}

	if !contains(labels(keys), "⟳ Refresh") {
		t.Fatalf("the card lost its refresh as well as its verbs: %v", labels(keys))
	}

	// The printer is not hidden and not called idle: it exists, it is printing.
	if !strings.Contains(text, "printing") || !strings.Contains(text, "milk-crate") {
		t.Fatalf("the card hides what the printer is doing:\n%s", text)
	}

	if !strings.Contains(text, "An administrator must grant control on this printer") {
		t.Fatalf("the card does not say what is missing:\n%s", text)
	}

	// And the whole call that fixes it, already filled in: this printer's real id,
	// which the module reads from the fleet, and this module's own principal. A
	// reader pastes it; nobody hunts for an opaque id.
	request := "POST /api/v1/grants/device/abc\n" +
		`{"relation": "operator", "subject": "sink:telegram-printer-farm"}`

	if !strings.Contains(text, request) {
		t.Fatalf("the card does not carry the request %q:\n%s", request, text)
	}

	// A placeholder that reads like an id is worse than saying nothing.
	for _, unwanted := range []string{"<printer id>", "<device id>", "$CONNECT", "/grants/device/\n"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("the card carries the placeholder %q instead of the id it knows:\n%s", unwanted, text)
		}
	}
}

// TestARequestWithNoIDIsRefusedRatherThanFaked is the other side of "fill it from
// what the module knows": when a half is missing it says so, and prints nothing
// shaped like an id that nobody can use.
func TestARequestWithNoIDIsRefusedRatherThanFaked(t *testing.T) {
	held := Controls{Asked: true, Subject: "sink:telegram-printer-farm"}

	text := held.request("")

	if strings.Contains(text, "/grants/device/ ") || strings.Contains(text, "<") {
		t.Fatalf("a card with no device id printed %q", text)
	}

	if !strings.Contains(text, "cannot spell the request out") {
		t.Fatalf("a card with no device id says %q", text)
	}

	if text := (Controls{Asked: true}).request("abc"); !strings.Contains(text, "cannot spell the request out") {
		t.Fatalf("a card with no principal says %q", text)
	}
}

// TestTheQuestionIsAboutThisModuleAndAboutNobodyElse is the one thing that makes
// the check worth making: no subject in the body, because the host refuses a
// question naming anybody else, and a module cannot grant itself.
func TestTheQuestionIsAboutThisModuleAndAboutNobodyElse(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	host := h.withControl()
	host.grant(true)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	asked := host.questions()

	if len(asked) != 1 {
		t.Fatalf("the card asked %d questions, want one", len(asked))
	}

	if asked[0].Subject != "" {
		t.Fatalf("the question named a subject %q, and the host answers only about the caller",
			asked[0].Subject)
	}

	if asked[0].Action != DeviceOperate || asked[0].ObjectType != DeviceObject || asked[0].ObjectID != "abc" {
		t.Fatalf("the question reads %+v, want operate on device abc", asked[0])
	}
}

// TestAGrantWrittenLaterShowsTheButtonsWithoutARestart is the promise an operator
// needs: the grant is written on the server, not in this module, so nothing here
// restarts and the next card drawn after the kept answer expires offers the verbs.
func TestAGrantWrittenLaterShowsTheButtonsWithoutARestart(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	host := h.withControl()
	host.grant(false)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	if contains(labels(mustKeys(t, h)), "Pause") {
		t.Fatal("the card offered Pause before the grant existed")
	}

	host.grant(true)
	h.clock.advance(ControlTTL + time.Second)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card again: %v", err)
	}

	if !contains(labels(mustKeys(t, h)), "Pause") {
		t.Fatalf("the grant appeared and the card still offers %v", labels(mustKeys(t, h)))
	}
}

// TestAnAnswerInsideTheKeptMinuteIsNotAskedAgain keeps the check off the repaint
// path: a card redrawn every couple of seconds asks the host once a minute, not
// once a repaint.
func TestAnAnswerInsideTheKeptMinuteIsNotAskedAgain(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	host := h.withControl()
	host.grant(true)

	for draw := 0; draw < 4; draw++ {
		h.clock.advance(5 * time.Second)

		if err := card(h.chat, Code("abc")); err != nil {
			t.Fatalf("open the card: %v", err)
		}
	}

	if asked := len(host.questions()); asked != 1 {
		t.Fatalf("four cards inside a minute asked %d questions, want 1", asked)
	}
}

// TestAccessDeniedDropsTheKeptAnswerAndWithholdsTheButtons is the case the cache
// can get wrong: the grant was taken back after this module had remembered a yes,
// and the press is the moment it finds out. The card is redrawn from a fresh
// answer, so it stops offering what the server will not do.
func TestAccessDeniedDropsTheKeptAnswerAndWithholdsTheButtons(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	host := h.withControl()
	host.grant(true)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	if !contains(labels(mustKeys(t, h)), "Pause") {
		t.Fatalf("the card offers %v before the press", labels(mustKeys(t, h)))
	}

	// The administrator takes the grant back, and the module's minute has not
	// expired: only the server's refusal can teach it.
	host.grant(false)
	h.farm.commandErr = errors.New(accessDenied)

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if err := h.chat.ConfirmVerb(pendingNonce(t, h)); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	if asked := len(host.questions()); asked != 2 {
		t.Fatalf("%d questions were asked, want the first and the one a refusal earns", asked)
	}

	text, keys := h.shownIn(t, h.chat.ChatID)

	t.Logf("the card of an uncontrollable printer reads:\n%s\nkeys: %v", text, labels(keys))

	for _, unwanted := range []string{"Pause", "Resume", "Stop"} {
		if contains(labels(keys), unwanted) {
			t.Fatalf("a printer the server refused offers %q: %v", unwanted, labels(keys))
		}
	}

	if !strings.Contains(text, "may read this printer and not control it") {
		t.Fatalf("the card does not say why the press failed:\n%s", text)
	}
}

// TestAPressAfterTheGrantIsTakenBackSendsNothing is the stale keyboard: a [Pause]
// drawn while the module held the grant stays pressable for ever, and the grant is
// asked about at the press rather than trusted from the button.
func TestAPressAfterTheGrantIsTakenBackSendsNothing(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	host := h.withControl()
	host.grant(true)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	host.grant(false)
	h.clock.advance(ControlTTL + time.Second)

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a printer this module may not operate was sent %v", sent)
	}

	if text, _ := h.shownIn(t, h.chat.ChatID); !strings.Contains(text, "may read this printer and not control it") {
		t.Fatalf("the chat reads %q", text)
	}
}

// TestAControllabilityChangeIsLoggedOnce is the log rule: a transition is a line,
// a check that found what it already held is not.
func TestAControllabilityChangeIsLoggedOnce(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	host := h.withControl()
	host.grant(false)

	for draw := 0; draw < 3; draw++ {
		h.clock.advance(5 * time.Second)

		if err := card(h.chat, Code("abc")); err != nil {
			t.Fatalf("open the card: %v", err)
		}
	}

	if lines := h.logs.count("may read it and not operate it"); lines != 1 {
		t.Fatalf("three cards on an uncontrollable printer wrote %d lines, want 1: %v",
			lines, h.logs.all())
	}

	host.grant(true)
	h.clock.advance(ControlTTL + time.Second)

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	if lines := h.logs.count("may operate it"); lines != 1 {
		t.Fatalf("the grant appearing wrote %d lines, want 1: %v", lines, h.logs.all())
	}
}

// TestAnUnansweredQuestionDoesNotHideAWorkingButton is the honest failure: a host
// that could not answer is not a host that said no, so the card keeps offering
// what the guard accepts rather than hiding control because somebody else's server
// hiccuped.
func TestAnUnansweredQuestionDoesNotHideAWorkingButton(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)

	host := h.withControl()
	host.err = errors.New("wirerpc: the host closed the session")

	if err := card(h.chat, Code("abc")); err != nil {
		t.Fatalf("open the card: %v", err)
	}

	if !contains(labels(mustKeys(t, h)), "Pause") {
		t.Fatalf("an unanswered question withheld the verbs: %v", labels(mustKeys(t, h)))
	}

	if lines := h.logs.count("could not be asked"); lines != 1 {
		t.Fatalf("%d lines about an unanswered question, want 1: %v", lines, h.logs.all())
	}
}

// TestTheHelpScreenCarriesTheGrantOnce is where the whole story lives: /help says
// that control is a second grant written per printer, once, and not on every card.
func TestTheHelpScreenCarriesTheGrantOnce(t *testing.T) {
	guard, err := LoadGuard()
	if err != nil {
		t.Fatalf("load the guard: %v", err)
	}

	page := HelpPage("Garage farm", guard, true, "sink:telegram-printer-farm")

	if got := strings.Count(page.Text, "Control is a second grant"); got != 1 {
		t.Fatalf("the help carries the grant explanation %d times, want 1:\n%s", got, page.Text)
	}

	if !strings.Contains(page.Text, "sink:telegram-printer-farm") {
		t.Fatalf("the help does not name the principal to grant to:\n%s", page.Text)
	}

	if !strings.Contains(page.Text, "Installing this module gave it reading only") {
		t.Fatalf("the help does not say installing grants reading:\n%s", page.Text)
	}

	// The help names no printer, so it prints no request: the card of the printer
	// that cannot be controlled carries it, with that printer's id in it.
	if !strings.Contains(page.Text, "prints the exact request, with that printer's own id") {
		t.Fatalf("the help does not say where the request is:\n%s", page.Text)
	}

	if strings.Contains(page.Text, "<printer id>") || strings.Contains(page.Text, "/api/v1/grants/") {
		t.Fatalf("the help prints a request it cannot fill in:\n%s", page.Text)
	}
}

// TestAPressOnAPrinterThatHasLeftTheFarmSendsNothing keeps the old answer for a
// button from Tuesday, with the control question in front of it.
func TestAPressOnAPrinterThatHasLeftTheFarmSendsNothing(t *testing.T) {
	h := newHarness(t)
	h.withPrinter("abc", "PRINTING", pauseCaps...)
	h.withPrinter("def", "IDLE", pauseCaps...)
	h.withControl()

	h.farm.snapshots = h.farm.snapshots[1:]

	if err := h.chat.AskPause(Code("abc")); err != nil {
		t.Fatalf("ask: %v", err)
	}

	if sent := h.farm.sent(); len(sent) != 0 {
		t.Fatalf("a printer that has left the farm was sent %v", sent)
	}

	if text, _ := h.shownIn(t, h.chat.ChatID); !strings.Contains(text, "not one I can see any more") {
		t.Fatalf("the chat reads %q", text)
	}
}

// mustKeys is the keyboard of the last screen drawn in the harness's chat.
func mustKeys(t *testing.T, h *harness) *telegram.InlineKeyboardMarkup {
	t.Helper()

	_, keys := h.shownIn(t, h.chat.ChatID)

	return keys
}
