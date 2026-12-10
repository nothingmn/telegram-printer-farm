package faults_test

import (
	"strings"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/faults"
)

// TestTheSteelSheetAndTheWrongFilamentAreCodesThisTableKnows is the pair the operator
// reported: a printer that cannot see the sheet, and a print started with the wrong
// filament. Both are firmware codes, and both must read as a sentence rather than a
// number.
func TestTheSteelSheetAndTheWrongFilamentAreCodesThisTableKnows(t *testing.T) {
	cases := []struct {
		code string
		want string
	}{
		{"13109", "steel sheet"},
		{"13805", "filament doesn't match"},
	}

	for _, held := range cases {
		said, ok := faults.Say(held.code)
		if !ok {
			t.Fatalf("%s is not in the table", held.code)
		}

		if !strings.Contains(said, held.want) {
			t.Fatalf("%s reads %q, which does not mention %q", held.code, said, held.want)
		}
	}
}

// TestTheSameFaultReadsTheSameOnEveryPrinter: the code carries the model in its first
// two digits, and a farm with an MK4 and an XL should not need two tables.
func TestTheSameFaultReadsTheSameOnEveryPrinter(t *testing.T) {
	mk4, ok := faults.Say("13109")
	if !ok {
		t.Fatal("13109 is not in the table")
	}

	xl, ok := faults.Say("17109")
	if !ok {
		t.Fatal("17109 is not in the table: the model digits are not the fault")
	}

	if mk4 != xl {
		t.Fatalf("the same fault reads two ways: MK4 %q, XL %q", mk4, xl)
	}
}

// TestACodeThisTableDoesNotKnowIsCarriedNotGuessed: an unknown number is shown with
// Prusa's article for it, which is the page the printer's own QR code opens.
func TestACodeThisTableDoesNotKnowIsCarriedNotGuessed(t *testing.T) {
	said := faults.Sentence("43999", "", []string{"Retry", "Abort"})

	if !strings.Contains(said, "43999") {
		t.Fatalf("the code is not in the sentence: %q", said)
	}

	if !strings.Contains(said, faults.HelpPrefix+"43999") {
		t.Fatalf("the article is not in the sentence: %q", said)
	}

	if !strings.Contains(said, "Retry / Abort") {
		t.Fatalf("the buttons are not in the sentence: %q", said)
	}

	if strings.Contains(said, "steel") || strings.Contains(said, "filament") {
		t.Fatalf("an unknown code was given a known fault's meaning: %q", said)
	}
}

// TestAKnownCodeIsNotGivenALinkItDoesNotNeed: the sentence is read on a phone, and one
// that already says what is wrong does not need an article beside it.
func TestAKnownCodeIsNotGivenALinkItDoesNotNeed(t *testing.T) {
	said := faults.Sentence("13109", "", []string{"Retry", "Ignore", "Abort"})

	if strings.Contains(said, "help.prusa3d.com") {
		t.Fatalf("a known code carries a link anyway: %q", said)
	}

	if !strings.Contains(said, "(13109)") {
		t.Fatalf("the code is missing: %q", said)
	}
}

// TestTheMachinesOwnWordingWins: a firmware that describes its dialog is describing the
// fault it is actually in, which beats this table's summary of the number.
func TestTheMachinesOwnWordingWins(t *testing.T) {
	said := faults.Sentence("13805", "Filament on spool 2 is PLA, the G-code wants ABS", nil)

	if !strings.Contains(said, "Filament on spool 2 is PLA") {
		t.Fatalf("the machine's words were dropped: %q", said)
	}
}

// TestSomethingThatIsNotACodeGetsNoLink: a title, a word, an empty string.
func TestSomethingThatIsNotACodeGetsNoLink(t *testing.T) {
	for _, notACode := range []string{"", "abc", "1310", "131090", "13a09"} {
		if link := faults.Help(notACode); link != "" {
			t.Fatalf("%q was treated as a code: %q", notACode, link)
		}
	}
}

// TestADialogWithNothingOnItStillReads: the state a printer reaches when the host has
// told us it is asking and the firmware has said nothing at all.
func TestADialogWithNothingOnItStillReads(t *testing.T) {
	said := faults.Sentence("", "", nil)

	if !strings.Contains(said, "dialog") {
		t.Fatalf("an empty dialog reads %q", said)
	}
}
