package notify

import (
	"strings"
	"testing"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
)

// TestADialogsWordingComesOutAsOneBoundedLine is the review finding on the second road
// a dialog travels: the same four fields arrive on the host's event frame, and nothing
// in a frame bounds a device's own strings. A firmware that publishes a paragraph as the
// body, or button labels with newlines in them, must not put that paragraph in a chat
// message or that newline in a key.
func TestADialogsWordingComesOutAsOneBoundedLine(t *testing.T) {
	long := strings.Repeat("the sheet is not where the printer expects it\n", 60)

	dialog := &events.Dialog{
		Code:    "13109",
		Title:   long,
		Text:    long,
		Buttons: []string{"Retry", "Ignore\nand carry on", strings.Repeat("Abort ", 40)},
	}

	words := dialogWords(dialog)

	if strings.ContainsAny(words, "\n\r\t") {
		t.Fatalf("the machine's words are %q, which is not one line", words)
	}

	if runes := len([]rune(words)); runes > maxDialogWords {
		t.Fatalf("the machine's words are %d runes, past the %d a line carries", runes, maxDialogWords)
	}

	labels := dialogButtonLabels(dialog)

	if len(labels) != len(dialog.Buttons) {
		t.Fatalf("%d labels for %d buttons: an empty one must keep its place", len(labels), len(dialog.Buttons))
	}

	for place, label := range labels {
		if strings.ContainsAny(label, "\n\r\t") {
			t.Fatalf("button %d reads %q, which is not one line", place, label)
		}

		// The cap counts the ellipsis, so a key is never longer than the ceiling itself.
		if runes := len([]rune(label)); runes > maxButtonText {
			t.Fatalf("button %d is %d characters, past the %d a key holds", place, runes, maxButtonText)
		}
	}

	// The place in the list is what a press carries, so a label the machine left empty
	// stays as an empty place rather than being dropped and shifting the ones after it.
	dialog.Buttons = []string{"Retry", "", "Abort"}

	if labels := dialogButtonLabels(dialog); len(labels) != 3 || labels[1] != "" || labels[2] != "Abort" {
		t.Fatalf("the labels are %q, want the empty one kept in its place", labels)
	}
}

// TestAPrinterWithNoDialogAddsNoWords is the other direction: nothing is invented for a
// frame that carries no dialog at all.
func TestAPrinterWithNoDialogAddsNoWords(t *testing.T) {
	if words := dialogWords(nil); words != "" {
		t.Fatalf("a frame with no dialog said %q", words)
	}

	if labels := dialogButtonLabels(nil); labels != nil {
		t.Fatalf("a frame with no dialog offered %q", labels)
	}
}
