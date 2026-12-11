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
			page := CardPage(snapshotOf("abc", held.state, true), deviceRecord("abc", held.state, held.caps...), guard, Controls{},
				time.Now(), nil, Facts{})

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

	page := FleetPage("Garage farm", []printer.Snapshot{stale}, time.Now(), nil)

	if !strings.Contains(page.Text, "not reporting (2h)") {
		t.Fatalf("the fleet line reads %q", page.Text)
	}

	if strings.Contains(page.Text, "printing 47%") {
		t.Fatalf("the fleet line repeats a progress nobody is reporting: %q", page.Text)
	}
}

// TestAFleetLineSaysWhatALivePrinterIsDoing is the other half.
func TestAFleetLineSaysWhatALivePrinterIsDoing(t *testing.T) {
	page := FleetPage("Garage farm", []printer.Snapshot{snapshotOf("abc", "PRINTING", true)}, time.Now(), nil)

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
		ID:        "0ddba11c-1111-2222-3333-444455556666",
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

	waiting := snapshotOf("abc", "ATTENTION", true)
	waiting.Issues = []printer.Issue{{Reason: reasonAwaitingOperator, Severity: "error", Detail: "Filament runout"}}

	pages := []Page{
		MenuPage("Garage farm"),
		FleetPage("Garage farm", []printer.Snapshot{long}, time.Now(), nil),
		CardPage(long, deviceRecord(long.ID, "PRINTING", VerbPause, VerbStop), guard, Controls{}, time.Now(), nil, Facts{}),
		ConfirmPage(long, deviceRecord(long.ID, "PRINTING", VerbPause, VerbStop), "abcdefgh", VerbStop),
		JobsPage(nil, time.Now()),
		AlertsPage("Garage farm", []printer.Snapshot{waiting}, store.VolumeAll, nil),
		PeoplePage(doc.PendingRequests(time.Now()), doc.PeopleList()),
		PersonPage(doc.People[0], "", false),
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

	page := FleetPage("Garage farm", []printer.Snapshot{one, two, three}, time.Now(), nil)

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

// TestTheConfirmationAsksForTheVerbItWasDrawnFor: the question, the two keys and the
// sentence about the cost are the verb's own, because a pause that asked "stop?" and a
// resume that offered "Keep printing" would be a confirmation about something else.
func TestTheConfirmationAsksForTheVerbItWasDrawnFor(t *testing.T) {
	cases := []struct {
		verb     string
		question string
		yes      string
		no       string
		cost     string
	}{
		{VerbPause, "Pause the print on Hermes MK4?", "Pause it", "Keep printing", "Resuming picks it up again."},
		{VerbResume, "Resume the print on Hermes MK4?", "Resume it", "Leave it paused", "carries on from where it stopped"},
		{VerbStop, "Stop the print on Hermes MK4?", "Stop it", "Keep printing", "cannot be undone"},
	}

	for _, held := range cases {
		page := ConfirmPage(snapshotOf("abc", "PRINTING", true), deviceRecord("abc", "PRINTING"), "abcdefgh", held.verb)

		if !strings.Contains(page.Text, held.question) {
			t.Fatalf("%s asks %q", held.verb, page.Text)
		}

		if !strings.Contains(page.Text, held.cost) {
			t.Fatalf("%s does not say what it costs: %q", held.verb, page.Text)
		}

		got := labels(page.Keys)

		if !contains(got, held.yes) || !contains(got, held.no) {
			t.Fatalf("%s offers %v, want %q and %q", held.verb, got, held.yes, held.no)
		}
	}
}

// TestTheConfirmationNamesTheCostInTheOperatorsUnits is decision 8: "are you sure?"
// is a speed bump, and the cost is what a person needs.
func TestTheConfirmationNamesTheCostInTheOperatorsUnits(t *testing.T) {
	page := ConfirmPage(snapshotOf("abc", "PRINTING", true), deviceRecord("abc", "PRINTING", VerbStop), "abcdefgh", VerbStop)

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

// TestTheAlertsScreenSeparatesWhatWantsAPersonFromWhatIsNotReporting is the two groups
// the operator asked for, kept apart because they mean different things: a dialog up
// on a machine wants a person to walk over, and a printer nobody can hear from is a
// question about the power or the network.
func TestTheAlertsScreenSeparatesWhatWantsAPersonFromWhatIsNotReporting(t *testing.T) {
	dialog := snapshotOf("abc", "ATTENTION", true)
	dialog.Name = "Hermes MK4"
	dialog.Issues = []printer.Issue{{
		Reason: reasonAwaitingOperator, Severity: "error", Detail: "Filament runout detected",
	}}

	unplugged := snapshotOf("def", "PRINTING", false)
	unplugged.Name = "Mini garage"
	unplugged.Age = 2 * time.Hour

	departed := snapshotOf("ghi", "IDLE", true)
	departed.Name = "Old MK3"
	departed.Issues = []printer.Issue{{Reason: reasonDeparted, Severity: "warning"}}
	departed.Age = 5 * time.Hour

	page := AlertsPage("Garage farm", []printer.Snapshot{dialog, unplugged, departed}, store.VolumeAll, nil)

	needsAt, notAt := strings.Index(page.Text, "Needs you:"), strings.Index(page.Text, "Not reporting:")

	if needsAt < 0 || notAt < 0 || notAt < needsAt {
		t.Fatalf("the two groups are not drawn in order:\n%s", page.Text)
	}

	needs := page.Text[needsAt:notAt]

	if !strings.Contains(needs, "Hermes MK4 — Filament runout detected") {
		t.Fatalf("the needs-you section reads %q, want the dialog's own words", needs)
	}

	if strings.Contains(needs, "Mini garage") || strings.Contains(needs, "Old MK3") {
		t.Fatalf("a printer nobody can hear from is under Needs you:\n%s", page.Text)
	}

	quiet := page.Text[notAt:]

	for _, want := range []string{"Mini garage — disconnected (last heard 2h ago)", "Old MK3 — departed"} {
		if !strings.Contains(quiet, want) {
			t.Fatalf("the not-reporting section %q does not say %q", quiet, want)
		}
	}

	if first := strings.SplitN(page.Text, "\n", 2)[0]; first != "Garage farm — 1 printer needs you · 2 not reporting." {
		t.Fatalf("the first line reads %q", first)
	}
}

// TestAnAlertsScreenWithNothingWaitingReadsAsGoodNews is the sentence a farmer reads
// when the answer is nothing: the first line says so, the screen does not print two
// empty headings, and the configuration is still under it, unchanged.
func TestAnAlertsScreenWithNothingWaitingReadsAsGoodNews(t *testing.T) {
	page := AlertsPage("Garage farm", []printer.Snapshot{snapshotOf("abc", "PRINTING", true)},
		store.VolumeErrors, nil)

	if first := strings.SplitN(page.Text, "\n", 2)[0]; first != "Garage farm — nothing needs you." {
		t.Fatalf("the first line reads %q", first)
	}

	if !strings.Contains(page.Text, "Every printer is reporting and none is waiting on a person.") {
		t.Fatalf("the screen does not say the farm is quiet:\n%s", page.Text)
	}

	if strings.Contains(page.Text, "Needs you:") || strings.Contains(page.Text, "Not reporting:") {
		t.Fatalf("a quiet alerts screen prints a group heading:\n%s", page.Text)
	}

	if !strings.Contains(page.Text, "Alerts in this chat: errors only.") {
		t.Fatalf("the volume line is missing:\n%s", page.Text)
	}

	if !contains(labels(page.Keys), "• Errors only") {
		t.Fatalf("the volume buttons read %v", labels(page.Keys))
	}
}

// TestAnAlertsScreenOnAFarmWithNoPrintersSaysWhy is the other quiet farm: nothing has
// been read, which is not the same sentence as "every printer is reporting".
func TestAnAlertsScreenOnAFarmWithNoPrintersSaysWhy(t *testing.T) {
	page := AlertsPage("Garage farm", nil, store.VolumeAll, nil)

	if !strings.Contains(page.Text, "no printers yet") {
		t.Fatalf("the screen reads %q", page.Text)
	}
}

// TestAMutedPrinterShowsAsMutedAndOffersTheWayBack is the per-printer control: the
// mute the store already keeps for this chat, drawn on the screen that groups by what
// wants a person.
func TestAMutedPrinterShowsAsMutedAndOffersTheWayBack(t *testing.T) {
	dialog := snapshotOf("abc", "ATTENTION", true)
	dialog.Name = "Hermes MK4"
	dialog.Issues = []printer.Issue{{Reason: reasonAwaitingOperator, Severity: "error"}}

	page := AlertsPage("Garage farm", []printer.Snapshot{dialog}, store.VolumeAll,
		func(deviceID string) bool { return deviceID == "abc" })

	if !strings.Contains(page.Text, "Hermes MK4 — a dialog is waiting on the machine · muted in this chat") {
		t.Fatalf("the muted row reads %q", page.Text)
	}

	if !contains(labels(page.Keys), "Unmute Hermes MK4") {
		t.Fatalf("the buttons read %v", labels(page.Keys))
	}
}

// TestAPersonIsRenderedAsAPersonNotARoleWord is the screen the operator rejected —
// "100000001 — admin". A row now reads as the name, the handle when Telegram gave one,
// and the role as a separate fact at the end.
func TestAPersonIsRenderedAsAPersonNotARoleWord(t *testing.T) {
	page := PeoplePage(
		[]store.Request{{ID: 9, Name: "Robin", Username: "robin"}},
		[]store.Person{
			{ID: 100000001, Name: "Rob Chartier", Username: "robchartier", Role: store.RoleAdmin},
			{ID: 7, Role: store.RoleAdmin},
		},
	)

	for _, want := range []string{
		"  Robin @robin · waiting",
		"  Rob Chartier @robchartier · admin",
		"  7 · admin",
	} {
		if !strings.Contains(page.Text, want) {
			t.Fatalf("the people screen %q does not carry %q", page.Text, want)
		}
	}

	if strings.Contains(page.Text, "the first admin") {
		t.Fatalf("a row invents a name:\n%s", page.Text)
	}

	for _, line := range strings.Split(page.Text, "\n") {
		if held := strings.TrimSpace(line); held == "admin" || held == "member" {
			t.Fatalf("a row is nothing but a role: %q", line)
		}
	}
}

// TestAPersonWithNothingInTheirProfileShowsTheIDRatherThanARoleWord is the seeded
// admin's row before Telegram has answered: the id is a fact and "admin" is not a name.
func TestAPersonWithNothingInTheirProfileShowsTheIDRatherThanARoleWord(t *testing.T) {
	page := PeoplePage(nil, []store.Person{{ID: 100000001, Role: store.RoleAdmin}})

	if !strings.Contains(page.Text, "  100000001 · admin") {
		t.Fatalf("the row reads %q", page.Text)
	}

	// A person whose name is known and whose handle is not needs no id in the middle of
	// the line: the name is the identity.
	named := PeoplePage(nil, []store.Person{{ID: 10, Name: "Robin", Role: store.RoleMember}})

	if !strings.Contains(named.Text, "  Robin · member") {
		t.Fatalf("the row reads %q", named.Text)
	}
}

// TestThePersonScreenNamesThemAndWhoLetThemIn is the same treatment one screen deeper: a
// person at the top, and a person where "let in by 100000001" used to be.
func TestThePersonScreenNamesThemAndWhoLetThemIn(t *testing.T) {
	person := store.Person{
		ID:      7,
		Name:    "Robin",
		Role:    store.RoleMember,
		AddedBy: 100000001,
		AddedAt: time.Date(2026, 11, 27, 15, 4, 0, 0, time.UTC),
	}

	page := PersonPage(person, "Rob Chartier @robchartier", false)

	for _, want := range []string{
		"Robin · member",
		"id 7",
		"let in by Rob Chartier @robchartier on 27 Nov 2026 15:04 UTC",
	} {
		if !strings.Contains(page.Text, want) {
			t.Fatalf("the person screen %q does not say %q", page.Text, want)
		}
	}
}

// TestTheCardSaysWhatTheMachineIsAsking is the operator's report: he put the printer into the
// wrong-filament state and the card read "attention" with three buttons under it. The sentence
// had been in the news line above the card, which dies with the process; the card is the
// printer's state and has to carry the question itself.
func TestTheCardSaysWhatTheMachineIsAsking(t *testing.T) {
	snapshot := printer.Snapshot{
		ID:        "abc",
		Name:      "Hermes MK4",
		Connected: true,
		State:     printer.Reading[string]{Value: "ATTENTION", Known: true},
		Dialogue: printer.Dialogue{
			ID:      "1338403021",
			Code:    "13805",
			Buttons: []string{"Change", "Ok", "Abort"},
		},
		Issues: []printer.Issue{{Reason: "awaiting_operator", Severity: "error"}},
	}

	page := CardPage(snapshot, deviceapi.Device{}, nil, Controls{}, time.Now().UTC(), nil, Facts{})

	if !strings.Contains(page.Text, "13805") {
		t.Fatalf("the card does not name the code the machine is asking with: %q", page.Text)
	}

	if !strings.Contains(page.Text, "filament") {
		t.Fatalf("the card does not say what the machine wants: %q", page.Text)
	}

	if !strings.HasPrefix(page.Text, "Hermes MK4 — attention") {
		t.Fatalf("the card's header is not the state word first: %q", page.Text)
	}
}
