package bot

import (
	"strings"
	"testing"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// The state word, the temperatures and the material below are the reading measured
// on the operator's printer during a filament change: BUSY, a nozzle at 240.1 with a
// target of 240, a bed at 23.4 with no target, an empty material name, and not one
// /job path anywhere in the tree.

// at is the moment the tests below draw their screens at. It is fixed so that an age
// is a number and not a thing that changes between two runs.
func at() time.Time { return time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC) }

// midChange is one printer standing in a filament change, as its tree reports it.
func midChange() printer.Snapshot {
	return printer.Snapshot{
		ID:        "abc",
		Name:      "Hermes MK4",
		Connected: true,
		State:     reading(printer.StateBusy),
		Job: printer.Job{
			Live:    true,
			Running: printer.Reading[bool]{Value: true, Known: true},
		},
		Nozzle:     printer.Temperature{Now: degrees(240.1), Target: degrees(240)},
		Bed:        printer.Temperature{Now: degrees(23.4), Target: degrees(0)},
		Material:   printer.Reading[string]{Value: "", Known: true},
		AxisZ:      degrees(46.85),
		LastChange: at().Add(-2 * time.Second),
		Age:        2 * time.Second,
	}
}

// reading is one state word the printer published.
func reading(word string) printer.Reading[string] {
	return printer.Reading[string]{Value: word, Known: true}
}

// degrees is one temperature in Celsius.
func degrees(value float64) printer.Reading[float64] {
	return printer.Reading[float64]{Value: value, Known: true}
}

// recalling is a Recall that answers one row for one printer, and nothing for any
// other: a memory is per printer and a screen must not read another one's.
func recalling(deviceID string, row store.Memory) Recall {
	return func(asked string) (store.Memory, bool) {
		if asked != deviceID {
			return store.Memory{}, false
		}

		return row, true
	}
}

// lineOf is one printer's line out of a screen, found by the name it leads with.
func lineOf(t *testing.T, text, name string) string {
	t.Helper()

	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, name+" — ") {
			return line
		}
	}

	t.Fatalf("no line for %q in:\n%s", name, text)

	return ""
}

// TestABusyPrinterWithNoJobSaysSoWithWhatItMeasured is the measured defect: during a
// filament change the tree carries no /job path at all, so the line that used to be
// made of a job said nothing a person could read as anything but "still printing".
// It now opens with the word the machine published and carries the readings that are
// actually there.
func TestABusyPrinterWithNoJobSaysSoWithWhatItMeasured(t *testing.T) {
	page := FleetPage("Garage farm", []printer.Snapshot{midChange()}, at(), nil)

	line := lineOf(t, page.Text, "Hermes MK4")

	for _, want := range []string{"Hermes MK4 — BUSY", "nozzle 240/240 C", "bed 23/0 C", "no filament loaded"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the line reads %q and does not say %q", line, want)
		}
	}

	// Nothing on the line may suggest a print: every /job path is absent, and a
	// percentage here would be one this module invented.
	if strings.Contains(line, "%") {
		t.Fatalf("a printer with no job is drawn with a percentage: %q", line)
	}

	if strings.Contains(line, "z ") {
		t.Fatalf("the line carries a height it was not asked for: %q", line)
	}
}

// TestAPrinterThatPublishedNoWordSaysUnknown is the plain word for a machine whose
// tree this build cannot read a state out of: a line is never empty.
func TestAPrinterThatPublishedNoWordSaysUnknown(t *testing.T) {
	silent := midChange()
	silent.State = printer.Reading[string]{}
	silent.Job = printer.Job{Live: true}

	line := lineOf(t, FleetPage("Garage farm", []printer.Snapshot{silent}, at(), nil).Text, "Hermes MK4")

	if !strings.HasPrefix(line, "Hermes MK4 — unknown") {
		t.Fatalf("a printer that published no word reads %q", line)
	}
}

// TestALineDrawsThePrintAPrinterWasStandingBetween is the case the operator walks
// into: the machine was printing, the print came off the bed, and the printer is busy
// with something else. The last print is still worth saying, and the words say it
// happened rather than that it is happening.
func TestALineDrawsThePrintAPrinterWasStandingBetween(t *testing.T) {
	zero := 0.0

	recall := recalling("abc", store.Memory{
		DeviceID: "abc",
		File:     "fence.gcode",
		Progress: &zero,
		SeenAt:   at().Add(-2 * time.Minute),
	})

	page := FleetPage("Garage farm", []printer.Snapshot{midChange()}, at(), recall)

	line := lineOf(t, page.Text, "Hermes MK4")

	for _, want := range []string{"BUSY", "last print fence.gcode at 0%", "seen 2m ago"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the line reads %q and does not say %q", line, want)
		}
	}

	// The zero above is a print at its first layer and it has to be drawn. What may
	// not be drawn is anything a person could read as "it is printing now".
	for _, unwanted := range []string{"printing", "% left", " done"} {
		if strings.Contains(line, unwanted) {
			t.Fatalf("a print that is over is drawn as %q: %q", unwanted, line)
		}
	}
}

// TestAPrintRememberedHalfAnHourAgoIsNotDrawn is the other end of the same rule: a
// row is a fact with an age, and past its window it stops being a fact worth a line.
func TestAPrintRememberedHalfAnHourAgoIsNotDrawn(t *testing.T) {
	half := 62.0

	recall := recalling("abc", store.Memory{
		DeviceID: "abc",
		File:     "fence.gcode",
		Progress: &half,
		SeenAt:   at().Add(-31 * time.Minute),
	})

	line := lineOf(t, FleetPage("Garage farm", []printer.Snapshot{midChange()}, at(), recall).Text, "Hermes MK4")

	if strings.Contains(line, "last print") {
		t.Fatalf("a print seen 31 minutes ago is still on the line: %q", line)
	}

	if !strings.Contains(line, "BUSY") {
		t.Fatalf("the state word went with the memory: %q", line)
	}
}

// TestAFilamentChangeIsDrawnOnlyWhenThisModuleAskedForOne is the one thing the module
// knows about BUSY that the tree does not: its own record of a press. It is drawn
// while it is young and it is never invented for a printer the module has asked
// nothing of.
func TestAFilamentChangeIsDrawnOnlyWhenThisModuleAskedForOne(t *testing.T) {
	asked := recalling("abc", store.Memory{DeviceID: "abc", AskedFilament: at().Add(-3 * time.Minute)})

	line := lineOf(t, FleetPage("Garage farm", []printer.Snapshot{midChange()}, at(), asked).Text, "Hermes MK4")

	if !strings.Contains(line, "changing filament") {
		t.Fatalf("a change this module asked for three minutes ago is not on the line: %q", line)
	}

	// Nobody asked, so nothing is said about why the machine is busy.
	quiet := lineOf(t, FleetPage("Garage farm", []printer.Snapshot{midChange()}, at(), nil).Text, "Hermes MK4")

	if strings.Contains(quiet, "changing filament") {
		t.Fatalf("a printer this module asked nothing of reads %q", quiet)
	}

	// Asked, but a quarter of an hour ago: past the window, and the machine is busy
	// with something this build cannot name.
	old := recalling("abc", store.Memory{DeviceID: "abc", AskedFilament: at().Add(-16 * time.Minute)})

	if stale := lineOf(t, FleetPage("Garage farm", []printer.Snapshot{midChange()}, at(), old).Text, "Hermes MK4"); strings.Contains(stale, "changing filament") {
		t.Fatalf("a change asked for sixteen minutes ago is still on the line: %q", stale)
	}

	// The same record on a printer that is printing: the print's own words are what
	// a person needs, and a filament change is not what is happening.
	printing := snapshotOf("abc", "PRINTING", true)
	printing.State = reading(printer.StatePrinting)

	if drawn := lineOf(t, FleetPage("Garage farm", []printer.Snapshot{printing}, at(), asked).Text, "Hermes MK4"); strings.Contains(drawn, "changing filament") {
		t.Fatalf("a printing printer is drawn as changing filament: %q", drawn)
	}
}

// TestALineIsHeldToItsWidthAndKeepsItsStateWord is the width rule: detail is dropped
// from the end, and the name and the state word are never among it.
//
// The two printers below report exactly the same readings. The short name has room
// for every fact; the long one has room for the two temperatures and not for the
// material, so the last fact is the one that goes.
func TestALineIsHeldToItsWidthAndKeepsItsStateWord(t *testing.T) {
	short := midChange()

	long := midChange()
	long.Name = strings.Repeat("hermes mk4 in the garage ", 3)
	long.Name = strings.TrimSpace(long.Name)

	shortLine := lineOf(t, FleetPage("Garage farm", []printer.Snapshot{short}, at(), nil).Text, short.Name)
	longLine := lineOf(t, FleetPage("Garage farm", []printer.Snapshot{long}, at(), nil).Text, long.Name)

	if !strings.Contains(shortLine, "no filament loaded") {
		t.Fatalf("the short line does not carry the whole reading: %q", shortLine)
	}

	if len([]rune(longLine)) > LineWidth {
		t.Fatalf("a line is %d characters wide: %q", len([]rune(longLine)), longLine)
	}

	if !strings.HasPrefix(longLine, long.Name+" — BUSY") {
		t.Fatalf("the clipped line lost its state word: %q", longLine)
	}

	if !strings.Contains(longLine, "nozzle 240/240 C") {
		t.Fatalf("the clipped line dropped detail it had room for: %q", longLine)
	}

	if strings.Contains(longLine, "no filament loaded") {
		t.Fatalf("the clipped line kept the fact at its end: %q", longLine)
	}
}

// TestTheCardSaysWhatThePrinterIsInTheMiddleOf is the same honesty one screen deeper:
// a card whose header ended in a dash and whose only job line was empty told a person
// nothing at all about a machine standing in a change.
func TestTheCardSaysWhatThePrinterIsInTheMiddleOf(t *testing.T) {
	zero := 18.0
	snapshot := midChange()

	recall := recalling("abc", store.Memory{
		DeviceID:      "abc",
		File:          "fence.gcode",
		Progress:      &zero,
		Printing:      72 * 60,
		SeenAt:        at().Add(-2 * time.Minute),
		AskedFilament: at().Add(-5 * time.Minute),
	})

	page := CardPage(snapshot, deviceRecord("abc", "BUSY"), nil, Controls{}, at(), recall, Facts{})

	for _, want := range []string{
		"Hermes MK4 — busy",
		"no filament loaded",
		"changing filament",
		"last print fence.gcode at 18%, printed 1h 12m, seen 2m ago",
		"nozzle 240/240 °C",
	} {
		if !strings.Contains(page.Text, want) {
			t.Fatalf("the card reads %q and does not say %q", page.Text, want)
		}
	}

	// A record with no state word and a reading with none either is still a word.
	blank := CardPage(printer.Snapshot{ID: "abc", Name: "Hermes MK4", Connected: true}, deviceRecord("abc", ""), nil, Controls{}, at(), nil, Facts{})

	if !strings.Contains(blank.Text, "Hermes MK4 — unknown") {
		t.Fatalf("a card with nothing to say about its state reads %q", blank.Text)
	}
}

// TestAChangeOfFilamentIsWrittenDownOnlyWhereTheQuestionIsAboutFilament is the rule
// that lets a line say why a machine is busy without guessing: the button's own words
// when they name filament, and the fault's code when the button is the bare "Change"
// that this firmware's filament question offers.
func TestAChangeOfFilamentIsWrittenDownOnlyWhereTheQuestionIsAboutFilament(t *testing.T) {
	cases := []struct {
		label string
		code  string
		want  bool
	}{
		// The machine's own words, whatever question they answer.
		{"Change filament", "13109", true},
		{"Load filament", "", true},
		// An MK4's filament question: the label alone says nothing, the code does.
		{"Change", "13805", true},
		{"Unload", "13806", true},
		// The same question's other answer keeps the filament it has.
		{"Ok", "13805", false},
		// A Change on a question that is about something else.
		{"Change", "13109", false},
		{"Ignore", "13109", false},
		{"", "13805", false},
	}

	for _, held := range cases {
		if got := namesFilamentChange(held.label, held.code); got != held.want {
			t.Fatalf("%q on %q answers %t, want %t", held.label, held.code, got, held.want)
		}
	}
}

// TestTheModuleWritesDownTheChangeItAskedFor is the store side of the same record: a
// confirmed dialog answer whose label names a filament change is written into the
// printer's row, and a confirmed answer to anything else is not. It is the row, and
// not the state word, that survives the restart a line has to survive.
func TestTheModuleWritesDownTheChangeItAskedFor(t *testing.T) {
	h := newHarness(t)
	code := h.withAsking("13805", "dlg-1", "Change", "Ok", "Abort")

	if err := h.chat.ConfirmDialog(strings.TrimPrefix(askDialog(t, h, code, "0"), "dy:")); err != nil {
		t.Fatalf("the confirmation was not handled: %v", err)
	}

	row, known := h.store.Doc().MemoryFor("abc")
	if !known || !row.AskedFilament.Equal(h.now) {
		t.Fatalf("the change this module asked for was written as %+v", row)
	}

	// The other answer on the same question keeps what is in the machine, so nothing
	// is written down about it.
	other := newHarness(t)
	code = other.withAsking("13805", "dlg-1", "Change", "Ok", "Abort")

	if err := other.chat.ConfirmDialog(strings.TrimPrefix(askDialog(t, other, code, "1"), "dy:")); err != nil {
		t.Fatalf("the confirmation was not handled: %v", err)
	}

	if row, known := other.store.Doc().MemoryFor("abc"); known {
		t.Fatalf("an answer that keeps the filament wrote down a change: %+v", row)
	}
}
