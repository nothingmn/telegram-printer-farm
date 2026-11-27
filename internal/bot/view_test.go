package bot

import (
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// TestTheCardOffersOnlyWhatTheStateAccepts is decision 7 as a test: Pause while
// printing, Resume while paused, never both, and Stop only in the states the guard
// names.
func TestTheCardOffersOnlyWhatTheStateAccepts(t *testing.T) {
	guard, err := LoadGuard()
	if err != nil {
		t.Fatalf("load the guard: %v", err)
	}

	cases := []struct {
		state string
		caps  []string
		want  []string
	}{
		{"PRINTING", []string{VerbPause, VerbResume, VerbStop}, []string{"Pause", "Stop"}},
		{"PAUSED", []string{VerbPause, VerbResume, VerbStop}, []string{"Resume", "Stop"}},
		{"ATTENTION", []string{VerbPause, VerbResume, VerbStop}, []string{"Stop"}},
		{"IDLE", []string{VerbPause, VerbResume, VerbStop}, nil},
		{"FINISHED", []string{VerbPause, VerbResume, VerbStop}, nil},
		{"ERROR", []string{VerbPause, VerbResume, VerbStop}, nil},
		// A printer that does not declare a verb never gets its button, whatever
		// state it is in.
		{"PRINTING", []string{VerbStop}, []string{"Stop"}},
	}

	for _, held := range cases {
		t.Run(held.state+"/"+strings.Join(held.caps, ","), func(t *testing.T) {
			page := CardPage(snapshotOf("abc", held.state, true), deviceRecord("abc", held.state, held.caps...), guard, Controls{})

			got := labels(page.Keys)

			for _, want := range held.want {
				if !contains(got, want) {
					t.Fatalf("a printer %s with %v offers %v, and %q is missing", held.state, held.caps, got, want)
				}
			}

			for _, unwanted := range []string{"Pause", "Resume", "Stop"} {
				if contains(held.want, unwanted) {
					continue
				}

				if contains(got, unwanted) {
					t.Fatalf("a printer %s with %v offers %v, and %q should not be there", held.state, held.caps, got, unwanted)
				}
			}

			if contains(got, "Pause") && contains(got, "Resume") {
				t.Fatalf("the card offers both Pause and Resume: %v", got)
			}
		})
	}
}

// TestAFleetLineSaysNotReportingRatherThanAStaleProgress is the board's honesty
// rule: a printer nothing has been heard from is not "printing 94%".
func TestAFleetLineSaysNotReportingRatherThanAStaleProgress(t *testing.T) {
	stale := snapshotOf("abc", "PRINTING", true)
	stale.Stale = true
	stale.Job.Live = false
	stale.Age = 2 * time.Hour

	page := FleetPage("Garage farm", []printer.Snapshot{stale}, time.Now())

	if !strings.Contains(page.Text, "not reporting (2h)") {
		t.Fatalf("the fleet line reads %q", page.Text)
	}

	if strings.Contains(page.Text, "printing 47%") {
		t.Fatalf("the fleet line repeats a progress nobody is reporting: %q", page.Text)
	}
}

// TestAFleetLineSaysWhatALivePrinterIsDoing is the other half.
func TestAFleetLineSaysWhatALivePrinterIsDoing(t *testing.T) {
	page := FleetPage("Garage farm", []printer.Snapshot{snapshotOf("abc", "PRINTING", true)}, time.Now())

	for _, want := range []string{"Hermes MK4", "printing 47%", "1h 12m left"} {
		if !strings.Contains(page.Text, want) {
			t.Fatalf("the fleet line %q does not say %q", page.Text, want)
		}
	}
}

// TestEveryButtonCarriesAShortIDAndNeverAName is the 64-byte budget: callback_data
// is capped, a printer's name is not, so the button displays the name and carries a
// code.
func TestEveryButtonCarriesAShortIDAndNeverAName(t *testing.T) {
	guard, err := LoadGuard()
	if err != nil {
		t.Fatalf("load the guard: %v", err)
	}

	long := printer.Snapshot{
		ID:        "07e893bb-1111-2222-3333-444455556666",
		Name:      strings.Repeat("a very long printer name ", 10),
		Connected: true,
		State:     printer.Reading[string]{Value: "PRINTING", Known: true},
		Job: printer.Job{
			Live:     true,
			Running:  printer.Reading[bool]{Value: true, Known: true},
			Progress: printer.Reading[float64]{Value: 47, Known: true},
		},
	}

	doc := store.Document{
		SchemaVersion: store.Version,
		People:        []store.Person{{ID: 2, Name: "Dana", Role: store.RoleAdmin}},
		Requests:      []store.Request{{ID: 9, Name: "Robin"}},
	}

	pages := []Page{
		MenuPage("Garage farm"),
		FleetPage("Garage farm", []printer.Snapshot{long}, time.Now()),
		CardPage(long, deviceRecord(long.ID, "PRINTING", VerbPause, VerbStop), guard, Controls{}),
		StopPage(long, deviceRecord(long.ID, "PRINTING", VerbPause, VerbStop), "abcdefgh"),
		JobsPage(nil, time.Now()),
		AlertsPage(store.VolumeAll),
		PeoplePage(doc.PendingRequests(time.Now()), doc.PeopleList()),
		PersonPage(doc.People[0], false),
		HelpPage("Garage farm", guard, true, "sink:telegram-printer-farm"),
	}

	for _, page := range pages {
		if page.Keys == nil {
			continue
		}

		for _, row := range page.Keys.InlineKeyboard {
			for _, key := range row {
				if key.CallbackData == "" {
					continue
				}

				if len(key.CallbackData) > MaxCallbackBytes {
					t.Fatalf("the screen %q carries %d bytes of callback data in %q",
						page.Screen, len(key.CallbackData), key.CallbackData)
				}

				if strings.Contains(key.CallbackData, " ") || strings.Contains(key.CallbackData, long.ID) {
					t.Fatalf("the screen %q carries %q, which is not a short stable id", page.Screen, key.CallbackData)
				}

				if strings.Contains(key.CallbackData, long.Name) {
					t.Fatalf("the screen %q carries the printer's name in callback data", page.Screen)
				}
			}
		}
	}
}

// TestTheFleetKeyboardIsTwoNamesToARow is decision 6: the keyboard at the bottom
// carries each printer's name, two to a row.
func TestTheFleetKeyboardIsTwoNamesToARow(t *testing.T) {
	one := snapshotOf("a", "IDLE", true)
	two := snapshotOf("b", "IDLE", true)
	two.Name = "Mini garage"
	three := snapshotOf("c", "IDLE", true)
	three.Name = "XL farm"

	page := FleetPage("Garage farm", []printer.Snapshot{one, two, three}, time.Now())

	if page.Keys == nil {
		t.Fatal("the fleet has no keyboard")
	}

	rows := page.Keys.InlineKeyboard

	if len(rows) != 3 {
		t.Fatalf("the keyboard has %d rows, want 3: %+v", len(rows), rows)
	}

	if len(rows[0]) != 2 || len(rows[1]) != 1 {
		t.Fatalf("the printer rows carry %d and %d names, want 2 and 1", len(rows[0]), len(rows[1]))
	}

	if rows[0][0].Text != "Hermes MK4" || rows[0][1].Text != "Mini garage" {
		t.Fatalf("the names read %q and %q", rows[0][0].Text, rows[0][1].Text)
	}

	if rows[2][0].Text != "⟳ Refresh" {
		t.Fatalf("the last row reads %q, want a refresh", rows[2][0].Text)
	}
}

// TestACodeRoundTripsThroughTheFleet is how a button from last week still names the
// printer it was drawn for, and how a button for a printer that left resolves to
// nothing.
func TestACodeRoundTripsThroughTheFleet(t *testing.T) {
	snapshots := []printer.Snapshot{snapshotOf("abc", "IDLE", true)}

	found, ok := Resolve(Code("abc"), snapshots)
	if !ok || found.ID != "abc" {
		t.Fatalf("a code did not resolve to its printer: %v %v", found.ID, ok)
	}

	if _, ok := Resolve(Code("gone"), snapshots); ok {
		t.Fatal("a code for a printer that left the fleet resolved to something")
	}
}

// TestTheHelpPageSaysWhyAButtonIsMissing is the question a screen that changes with
// printer state creates.
func TestTheHelpPageSaysWhyAButtonIsMissing(t *testing.T) {
	guard, err := LoadGuard()
	if err != nil {
		t.Fatalf("load the guard: %v", err)
	}

	page := HelpPage("Garage farm", guard, true, "sink:telegram-printer-farm")

	for _, want := range []string{"Pause, Resume and Stop appear only when", "xbuddy", "no snapshot button"} {
		if !strings.Contains(page.Text, want) {
			t.Fatalf("the help page does not say %q:\n%s", want, page.Text)
		}
	}
}

// TestTheMenuCarriesTheCommandsAsButtons is decision 4: /start is the menu, and the
// menu is buttons.
func TestTheMenuCarriesTheCommandsAsButtons(t *testing.T) {
	page := MenuPage("Garage farm")

	got := labels(page.Keys)

	for _, want := range []string{"Fleet", "Jobs", "Alerts", "People", "Help"} {
		if !contains(got, want) {
			t.Fatalf("the menu offers %v, and %q is missing", got, want)
		}
	}
}

// TestThePeopleScreenShowsTheDoorAndTheList is decision 10: who is waiting with a
// button each, then who is in as a name button.
func TestThePeopleScreenShowsTheDoorAndTheList(t *testing.T) {
	page := PeoplePage(
		[]store.Request{{ID: 9, Name: "Robin"}},
		[]store.Person{{ID: 2, Name: "Dana", Role: store.RoleAdmin}},
	)

	got := labels(page.Keys)

	for _, want := range []string{"Let in Robin", "Deny Robin", "Dana"} {
		if !contains(got, want) {
			t.Fatalf("the people screen offers %v, and %q is missing", got, want)
		}
	}

	if !strings.Contains(page.Text, "Waiting:") || !strings.Contains(page.Text, "admin") {
		t.Fatalf("the people screen reads %q", page.Text)
	}
}

// TestTheConfirmationNamesTheCostInTheOperatorsUnits is decision 8: "are you sure?"
// is a speed bump, and the cost is what a person needs.
func TestTheConfirmationNamesTheCostInTheOperatorsUnits(t *testing.T) {
	page := StopPage(snapshotOf("abc", "PRINTING", true), deviceRecord("abc", "PRINTING", VerbStop), "abcdefgh")

	for _, want := range []string{"Stop the print on Hermes MK4?", "47% done", "1h 12m left", "PETG loaded", "cannot be undone"} {
		if !strings.Contains(page.Text, want) {
			t.Fatalf("the confirmation %q does not say %q", page.Text, want)
		}
	}

	got := labels(page.Keys)

	if !contains(got, "Stop it") || !contains(got, "Keep printing") {
		t.Fatalf("the confirmation offers %v", got)
	}
}

// TestAJobsLineNeverCallsUnknownAFailure is the same rule the notification keeps,
// on the screen.
func TestAJobsLineNeverCallsUnknownAFailure(t *testing.T) {
	ended := time.Now()

	page := JobsPage([]deviceapi.Job{{
		ID:      "j1",
		Outcome: "unknown",
		Ended:   &ended,
	}}, time.Now())

	if strings.Contains(page.Text, "failed") {
		t.Fatalf("an unknown end was rendered as a failure: %q", page.Text)
	}

	if !strings.Contains(page.Text, "don't know how it ended") {
		t.Fatalf("the jobs line reads %q", page.Text)
	}
}

// labels is every button label on one keyboard, in the order a person reads them.
func labels(keys *telegram.InlineKeyboardMarkup) []string {
	if keys == nil {
		return nil
	}

	out := make([]string, 0, len(keys.InlineKeyboard))

	for _, row := range keys.InlineKeyboard {
		for _, key := range row {
			out = append(out, key.Text)
		}
	}

	return out
}

// contains reports whether one label is in a list.
func contains(list []string, want string) bool {
	for _, held := range list {
		if held == want {
			return true
		}
	}

	return false
}
