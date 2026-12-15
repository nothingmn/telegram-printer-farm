package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/events"
	"github.com/nothingmn/telegram-printer-farm/internal/faults"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Page is one screen: what it says, what it offers, and which printer or person
// it is about.
//
// A screen is never posted twice. Its fields are what the board remembers when it
// edits the message this screen belongs in, so a Refresh redraws the screen that is
// already there rather than starting over. Device is the one field that also decides
// where the screen lands: a page naming a printer is drawn in that printer's own
// message, and a page naming none is drawn in the chat's console.
type Page struct {
	// Screen is the word the store keeps for what this message draws.
	Screen string
	// Text is the message body: plain text, no parse mode.
	Text string
	// Keys is the keyboard under it, and nil for a screen with no buttons.
	Keys *telegram.InlineKeyboardMarkup
	// Device is the printer a card or a confirmation is about.
	Device string
	// Person is the person a person screen is about.
	Person int64
	// Shows is every printer this screen draws, for the two screens that draw the
	// whole farm: the fleet lists each of them and the alerts screen groups them. A
	// screen about one printer names it in Device instead, and a screen about none
	// shows nothing. It is what decides whose news a message carries: a message
	// carries the lines of every printer it shows, so the console and a card can
	// never disagree about what happened to the machine they both display.
	Shows []string
}

// Builder builds one screen, and runs on the send queue's goroutine, so it may
// make host calls. That is deliberate: a handler that read a printer on the poll
// goroutine would hold up the next update, and the host's own deadline on a call
// into this module is ten seconds.
type Builder func(ctx context.Context) (Page, error)

// ErrNoPaint reports a build with nothing to draw: the chat is on a screen a
// repaint does not redraw — a confirmation somebody is reading, a list somebody
// asked for — and the message is left exactly as it is. The board answers it with
// silence rather than an edit, and logs nothing.
var ErrNoPaint = errors.New("bot: this screen is not one to repaint")

// Static is a builder for a screen that needs no read.
func Static(page Page) Builder {
	return func(context.Context) (Page, error) { return page, nil }
}

// ---- keys ----------------------------------------------------------------

// btn is one inline key: what a person reads, and the callback data behind it.
func btn(text, data string) telegram.InlineKeyboardButton {
	return telegram.InlineKeyboardButton{Text: text, CallbackData: data}
}

// keyboard lays out rows.
func keyboard(rows ...[]telegram.InlineKeyboardButton) *telegram.InlineKeyboardMarkup {
	kept := make([][]telegram.InlineKeyboardButton, 0, len(rows))

	for _, row := range rows {
		if len(row) > 0 {
			kept = append(kept, row)
		}
	}

	if len(kept) == 0 {
		return nil
	}

	return &telegram.InlineKeyboardMarkup{InlineKeyboard: kept}
}

// back is the one way out of a screen, and the reason a chat never accumulates
// messages: it edits the message that is already there.
func back(data, text string) telegram.InlineKeyboardButton {
	if text == "" {
		text = "‹ Farm"
	}

	return btn(text, data)
}

// clipText shortens a button label. The name a person reads is shortened for
// the key and never for the callback data, which carries a code instead.
func clipText(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))

	if len(runes) <= limit {
		return string(runes)
	}

	return string(runes[:limit-1]) + "…"
}

// ---- the menu ------------------------------------------------------------

// MenuPage is what /start answers an allowed person with: the commands as
// buttons, so a phone never has to type a slash.
func MenuPage(farmName string) Page {
	return Page{
		Screen: store.ScreenMenu,
		Text: farmName + " is here.\n\nEverything this bot does is a button below, " +
			"or the same command typed with a slash.",
		Keys: keyboard(
			[]telegram.InlineKeyboardButton{btn("Fleet", "fl"), btn("Jobs", "jb")},
			[]telegram.InlineKeyboardButton{btn("Alerts", "al"), btn("People", "pp"), btn("Help", "hp")},
		),
	}
}

// ---- the fleet -----------------------------------------------------------

// FleetPage draws every printer the module may see, one line each.
//
// The line obeys the reading rules internal/printer exists for: a printer that is
// connected and fresh says what it is doing in the present tense with the numbers
// the live readings will hand over, and a printer nothing has been heard from
// says "not reporting" and how long, rather than repeating a progress that
// stopped moving an hour ago.
//
// Every line opens with the state word, because a line with nothing where the state
// should be reads as "still printing" — the one thing that is not true of a machine
// standing still in a filament change. recall is what this module remembers about
// each printer, and may be nil.
func FleetPage(farmName string, snapshots []printer.Snapshot, at time.Time, recall Recall) Page {
	if len(snapshots) == 0 {
		return Page{
			Screen: store.ScreenFleet,
			Text: farmName + " — no printers yet.\n\n" +
				"This Connect instance knows none, or this module has not read them yet.",
			Keys: keyboard([]telegram.InlineKeyboardButton{btn("⟳ Refresh", "rf")}),
		}
	}

	reporting := 0

	lines := make([]string, 0, len(snapshots)+1)

	for _, snapshot := range snapshots {
		if !snapshot.Stale && snapshot.Connected {
			reporting++
		}

		lines = append(lines, fleetLine(snapshot, at, recall))
	}

	header := fmt.Sprintf("%s · %d of %s reporting · %s",
		farmName, reporting, plural(len(snapshots), "printer"), at.UTC().Format("15:04")+" UTC")

	text := header + "\n" + strings.Join(lines, "\n")

	return Page{
		Screen: store.ScreenFleet,
		Text:   trim(text),
		Keys:   fleetKeys(snapshots),
		Shows:  deviceIDs(snapshots),
	}
}

// deviceIDs is the printers one screen draws, in the order it draws them: the key the
// news above that message is read under.
func deviceIDs(snapshots []printer.Snapshot) []string {
	ids := make([]string, 0, len(snapshots))

	for _, snapshot := range snapshots {
		ids = append(ids, snapshot.ID)
	}

	return ids
}

// fleetLine is one printer's line: its name, the state word the machine published,
// and what is measured beside it.
//
// The word is never left out and never dropped, because it is what tells a reader
// whether the machine is printing, waiting on a person or standing in the middle of
// something. A printer that has told this module about a print it is running is
// drawn in the words this board has always used; every other printer gets the
// machine's own token and the measured detail behind it, which is what fills the
// line a blank used to be.
func fleetLine(snapshot printer.Snapshot, at time.Time, recall Recall) string {
	name := nameOf(snapshot)

	if !snapshot.Connected || snapshot.Stale {
		// The word stays — it is the last one the machine published — and every
		// number goes, because a temperature read two hours ago is not a
		// temperature now.
		return holdTogether(name+" — "+stateWord(snapshot),
			[]string{"not reporting (" + duration(snapshot.Age) + ")"})
	}

	if snapshot.Terminal() {
		line := name + " — " + wordOf(snapshot)

		if progress := snapshot.Job.Progress; progress.Known {
			line += " at " + percent(progress.Value) + "%"
		}

		return line + " (" + age(snapshot.Age) + ")"
	}

	if progress, ok := snapshot.LiveProgress(); ok {
		line := name + " — " + wordOf(snapshot) + " " + percent(progress) + "%"

		if left, known := snapshot.LiveRemaining(); known {
			line += ", " + duration(left) + " left"
		}

		return line
	}

	return holdTogether(name+" — "+stateWord(snapshot), measured(snapshot, at, recall))
}

// measured is what a line can say beside a state word, in the order it reads: the
// two heaters, then what is loaded, then what this module itself did, then what it
// remembers.
//
// The order is also the order detail is dropped in, so the last of it is the weakest
// fact on the line: a print that is over is worth less to a person than a machine
// that is hot, empty and being loaded right now.
func measured(snapshot printer.Snapshot, at time.Time, recall Recall) []string {
	parts := temperatureParts(snapshot)

	for _, part := range []string{
		materialPart(snapshot),
		filamentPart(snapshot, at, recall),
		rememberedPart(snapshot, at, recall),
	} {
		if part != "" {
			parts = append(parts, part)
		}
	}

	return parts
}

// temperatureParts is each heater the machine reported, in the order a person reads
// them, with the target it is heating to.
func temperatureParts(snapshot printer.Snapshot) []string {
	readings := []struct {
		name        string
		temperature printer.Temperature
	}{
		{"nozzle", snapshot.Nozzle},
		{"bed", snapshot.Bed},
	}

	parts := make([]string, 0, len(readings))

	for _, held := range readings {
		if part := temperaturePart(held.name, held.temperature); part != "" {
			parts = append(parts, part)
		}
	}

	return parts
}

// temperaturePart is one heater as a line says it: "nozzle 240/240 C". A heater
// whose reading is unknown says nothing at all, and one whose target is unknown
// loses only the half after the slash — the reading is the measurement and the
// target is the intention, and a line may carry one without the other.
func temperaturePart(name string, temperature printer.Temperature) string {
	if !temperature.Now.Known {
		return ""
	}

	held := fmt.Sprintf("%s %.0f", name, temperature.Now.Value)

	if temperature.Target.Known {
		held += fmt.Sprintf("/%.0f", temperature.Target.Value)
	}

	return held + " C"
}

// materialPart says an empty spool holder out loud. It answers nothing for a
// printer that has not mentioned material, because "not mentioned" is not "empty",
// and it answers nothing for a printer with material loaded, because the card
// already names what is in it beside the print that is using it.
func materialPart(snapshot printer.Snapshot) string {
	material := snapshot.Material
	if !material.Known || strings.TrimSpace(material.Value) != "" {
		return ""
	}

	return "no filament loaded"
}

// filamentPart says what this module itself asked for: an operator pressed a button
// whose label named a filament change, and the machine has been busy with it since.
//
// It is not a reading of BUSY and does not pretend to be one — BUSY covers heating,
// mesh levelling and calibration, and nothing in the state tree tells them apart. It
// is drawn only while all three of its conditions hold: the machine is busy, it has
// told this module about no print, and this module's own record of the press is
// younger than FilamentChangeFor. A printer whose module has asked for nothing says
// nothing here, which is the honest answer to "what is it busy with".
func filamentPart(snapshot printer.Snapshot, at time.Time, recall Recall) string {
	if printOnTheBed(snapshot) {
		return ""
	}

	word := snapshot.Word()
	if !word.Known || !strings.EqualFold(strings.TrimSpace(word.Value), printer.StateBusy) {
		return ""
	}

	row, known := remember(recall, snapshot.ID)
	if !known || row.AskedFilament.IsZero() || at.Sub(row.AskedFilament) > FilamentChangeFor {
		return ""
	}

	return "changing filament"
}

// rememberedPart is the print the machine was standing between when it had one, said
// in words that cannot be read as printing: what it was, how far it got, and how
// long ago this module saw it.
func rememberedPart(snapshot printer.Snapshot, at time.Time, recall Recall) string {
	row, known := remembered(snapshot, at, recall)
	if !known {
		return ""
	}

	return lastPrint(row) + ", seen " + age(at.Sub(row.SeenAt))
}

// rememberedCard is the same print with the one fact a card has room for and a line
// does not: how long the machine had been printing it.
func rememberedCard(snapshot printer.Snapshot, at time.Time, recall Recall) string {
	row, known := remembered(snapshot, at, recall)
	if !known {
		return ""
	}

	held := lastPrint(row)

	if row.Printing > 0 {
		held += ", printed " + duration(time.Duration(row.Printing)*time.Second)
	}

	return held + ", seen " + age(at.Sub(row.SeenAt))
}

// remembered answers the row a screen may draw for this printer, and false for every
// printer a screen may not: one with a print on the bed now, whose own readings say
// more than any memory, and one whose row is older than RememberedFor.
func remembered(snapshot printer.Snapshot, at time.Time, recall Recall) (store.Memory, bool) {
	if printOnTheBed(snapshot) {
		return store.Memory{}, false
	}

	row, known := remember(recall, snapshot.ID)
	if !known || strings.TrimSpace(row.File) == "" {
		return store.Memory{}, false
	}

	if row.SeenAt.IsZero() || at.Sub(row.SeenAt) > RememberedFor {
		return store.Memory{}, false
	}

	return row, true
}

// lastPrint is the remembered print in the words both screens use. A row the machine
// never gave a progress for says so by saying nothing: "at ?%" is not a reading.
func lastPrint(row store.Memory) string {
	held := "last print " + strings.TrimSpace(row.File)

	if row.Progress != nil {
		held += " at " + percent(*row.Progress) + "%"
	}

	return held
}

// fleetKeys is one button per printer, two to a row, each displaying the name and
// carrying its short stable id.
func fleetKeys(snapshots []printer.Snapshot) *telegram.InlineKeyboardMarkup {
	rows := make([][]telegram.InlineKeyboardButton, 0, len(snapshots)/2+2)
	row := make([]telegram.InlineKeyboardButton, 0, 2)

	for _, snapshot := range snapshots {
		row = append(row, btn(clipText(nameOf(snapshot), 28), "c:"+Code(snapshot.ID)))

		if len(row) == 2 {
			rows = append(rows, row)
			row = make([]telegram.InlineKeyboardButton, 0, 2)
		}
	}

	rows = append(rows, row)
	rows = append(rows, []telegram.InlineKeyboardButton{btn("⟳ Refresh", "rf")})

	return keyboard(rows...)
}

// ---- one printer ---------------------------------------------------------

// CardPage draws one printer: what it is doing, what is loaded, how far it has
// got, and the controls its state actually accepts.
//
// The buttons are a function of the guard and the printer's declared
// capabilities, never a hardcoded list: a printer that does not accept
// pause_print in the state it is in does not get a Pause button, and one that
// accepts neither pause nor resume gets neither.
//
// They are a function of one more thing, and it is the platform's answer rather
// than the printer's: whether this module holds the operate class on this
// machine. Installing a module grants reading, and control is written per printer
// by an administrator, so until that grant exists the card offers no verb at all
// and says what to do about it. The printer is still drawn — it exists, it is
// printing, its numbers are here — because withholding the fact would be a worse
// lie than withholding the buttons.
//
// The header always carries a state word, for the reason the fleet line does: a
// card that ends its first line in a dash tells a person nothing about a machine
// standing in the middle of a filament change. recall is what this module remembers
// about the printer, and may be nil. facts is what the process remembers about the
// commands it has sent to it: the wait it draws and whether a Reset is offered, both
// of which are the caller's to work out and neither of which this function invents.
func CardPage(snapshot printer.Snapshot, device deviceapi.Device, guard *Guard, controls Controls,
	at time.Time, recall Recall, facts Facts,
) Page {
	name := nameOf(snapshot)

	header := name + " — " + cardState(snapshot, device)

	lines := []string{header}

	// What the machine is asking, in the machine's own words or the fault table's, on the card
	// itself.
	//
	// It used to live only in the news line above the card, and that line is memory: a module
	// restarted five minutes after a dialog went up left a card reading "attention" with three
	// buttons under it and nothing saying what they answered. The card is the printer's state,
	// so the question belongs on it and stays until the machine stops asking.
	if snapshot.Dialogue.AsksAnything() {
		if asked := attentionWording(snapshot); asked != "" {
			lines = append(lines, asked)
		}
	}

	// The wait is the second line, because it is the answer to a press that has not
	// landed yet: a card that said nothing about it looked like a press that did
	// nothing, and the operator pressed again.
	if facts.Wait != "" {
		lines = append(lines, facts.Wait)
	}

	if detail := cardDetail(snapshot, at, recall); detail != "" {
		lines = append(lines, detail)
	}

	if temperatures := cardTemperatures(snapshot); temperatures != "" {
		lines = append(lines, temperatures)
	}

	if !snapshot.Connected || snapshot.Stale {
		lines = append(lines, "last heard "+age(snapshot.Age))
	}

	if !controls.Offers() {
		lines = append(lines, "", controls.refusal(), "", controls.request(snapshot.ID))
	}

	rows := make([][]telegram.InlineKeyboardButton, 0, 3)

	// The machine's own buttons come first when it is asking something, because they
	// are the answer to the one thing on this card that is waiting for a person. They
	// are the same keys a press answers against, drawn from the same reading, so the
	// label a person presses is the label the confirmation is checked against.
	if snapshot.Dialogue.AsksAnything() {
		rows = append(rows, notify.DialogKeys(Code(snapshot.ID), snapshot.Dialogue.Buttons)...)
	}

	if controls.Offers() {
		rows = append(rows, cardActions(snapshot, device, guard, facts))
	}

	rows = append(rows, []telegram.InlineKeyboardButton{
		btn("⟳ Refresh", "rf"),
		back("fl", "‹ Farm"),
	})

	return Page{
		Screen: store.ScreenCard,
		Text:   trim(strings.Join(lines, "\n")),
		Keys:   keyboard(rows...),
		Device: snapshot.ID,
	}
}

// cardState is the card's spelling of the state word: the record's own word, which
// is the freshest this module holds, and the reading's when the record carried none.
// A printer this build cannot name a state for still says "unknown" rather than
// nothing, which is the whole point of the header.
func cardState(snapshot printer.Snapshot, device deviceapi.Device) string {
	if held := strings.TrimSpace(stateOf(device)); held != "" {
		return strings.ToLower(held)
	}

	if held := stateWord(snapshot); held != unknownWord {
		return strings.ToLower(held)
	}

	return unknownWord
}

// cardDetail is the job line: the file, the material, how far it has got and how
// long is left — each only when the reading is live.
//
// A printer with no print behind its state word gets the same measured detail the
// fleet line carries instead: what is loaded, what this module itself asked for, and
// the print it was standing between. The card has room for one fact the line does
// not, which is how long that print had been running.
func cardDetail(snapshot printer.Snapshot, at time.Time, recall Recall) string {
	parts := make([]string, 0, 4)

	if printOnTheBed(snapshot) {
		if file := jobFile(snapshot); file != "" {
			parts = append(parts, file)
		}

		if material := snapshot.Material; material.Known && strings.TrimSpace(material.Value) != "" {
			parts = append(parts, material.Value)
		}

		if progress, ok := snapshot.LiveProgress(); ok {
			parts = append(parts, percent(progress)+"%")
		}

		if left, ok := snapshot.LiveRemaining(); ok {
			parts = append(parts, duration(left)+" left")
		}

		return strings.Join(parts, " · ")
	}

	for _, part := range []string{
		materialPart(snapshot),
		filamentPart(snapshot, at, recall),
		rememberedCard(snapshot, at, recall),
	} {
		if part != "" {
			parts = append(parts, part)
		}
	}

	return strings.Join(parts, " · ")
}

// cardTemperatures is the one line of numbers a person glances at, and only the
// readings the printer actually reported.
func cardTemperatures(snapshot printer.Snapshot) string {
	readings := make([]string, 0, 3)

	if now, target := snapshot.Nozzle.Now, snapshot.Nozzle.Target; now.Known {
		held := fmt.Sprintf("%.0f", now.Value)
		if target.Known {
			held += fmt.Sprintf("/%.0f", target.Value)
		}

		readings = append(readings, "nozzle "+held+" °C")
	}

	if now, target := snapshot.Bed.Now, snapshot.Bed.Target; now.Known {
		held := fmt.Sprintf("%.0f", now.Value)
		if target.Known {
			held += fmt.Sprintf("/%.0f", target.Value)
		}

		readings = append(readings, "bed "+held+" °C")
	}

	if z := snapshot.AxisZ; z.Known {
		readings = append(readings, fmt.Sprintf("z %.1f mm", z.Value))
	}

	return strings.Join(readings, " · ")
}

// cardActions is the row of controls, derived from the guard.
//
// Reset is the one key the guard cannot answer for. The platform advertises
// reset_printer and this build's state table does not carry it, so it is offered on
// this module's own reading of a wedged machine instead — which is a narrower and a
// later question than "does this state accept this verb", and is why the key is last
// on the row.
func cardActions(snapshot printer.Snapshot, device deviceapi.Device, guard *Guard, facts Facts) []telegram.InlineKeyboardButton {
	code := Code(snapshot.ID)
	state := stateOf(device)

	keys := make([]telegram.InlineKeyboardButton, 0, 3)

	if guard.AcceptsVerb(device.Capabilities, device.Driver, state, VerbPause) {
		keys = append(keys, btn("Pause", "pa:"+code))
	}

	if guard.AcceptsVerb(device.Capabilities, device.Driver, state, VerbResume) {
		keys = append(keys, btn("Resume", "rs:"+code))
	}

	if guard.AcceptsVerb(device.Capabilities, device.Driver, state, VerbStop) {
		keys = append(keys, btn("Stop", "st:"+code))
	}

	// Reset is offered on this module's own reading of a stuck machine, and only where the
	// printer declares the verb. The platform's state table does not carry reset_printer, so the
	// guard cannot answer for it; the capability check is what can.
	if facts.Stuck && holds(device.Capabilities, VerbReset) {
		keys = append(keys, btn("Reset", "rq:"+code))
	}

	return keys
}

// jobFile is what a person calls the file being printed, without the path the
// machine keeps it at.
func jobFile(snapshot printer.Snapshot) string {
	for _, held := range []printer.Reading[string]{snapshot.Job.Display, snapshot.Job.Path} {
		if !held.Known {
			continue
		}

		name := strings.TrimSpace(held.Value)
		if slash := strings.LastIndexAny(name, `/\`); slash >= 0 {
			name = name[slash+1:]
		}

		if name != "" {
			return name
		}
	}

	return ""
}

// ---- the confirmation -----------------------------------------------------

// ConfirmPage is the in-place confirmation every verb on a card earns.
//
// Pause and resume are reversible and stop is not, so the two say different things
// about the cost — but all three ask the same question, in the operator's own
// units: how far the print has got, how long is left, what is loaded, because "are
// you sure?" is a speed bump and not a confirmation. The confirm key carries a
// nonce that dies in sixty seconds: callback_data lives for ever in a chat's
// history, and a Stop button from Tuesday is pressable on Friday.
func ConfirmPage(snapshot printer.Snapshot, device deviceapi.Device, nonce, verb string) Page {
	lines := []string{"", ""}

	yes, no := "Stop it", "Keep printing"

	switch verb {
	case VerbPause:
		lines[0] = "Pause the print on " + nameOf(snapshot) + "?"
		yes, no = "Pause it", "Keep printing"
	case VerbResume:
		lines[0] = "Resume the print on " + nameOf(snapshot) + "?"
		yes, no = "Resume it", "Leave it paused"
	case VerbReset:
		lines[0] = "Reset " + nameOf(snapshot) + "?"
		yes, no = "Reset it", "Leave it"
	default:
		lines[0] = "Stop the print on " + nameOf(snapshot) + "?"
	}

	parts := make([]string, 0, 3)

	if file := jobFile(snapshot); file != "" {
		parts = append(parts, file)
	}

	if progress, ok := snapshot.LiveProgress(); ok {
		parts = append(parts, percent(progress)+"% done")
	}

	if left, ok := snapshot.LiveRemaining(); ok {
		parts = append(parts, duration(left)+" left")
	}

	if material := snapshot.Material; material.Known && strings.TrimSpace(material.Value) != "" {
		parts = append(parts, material.Value+" loaded")
	}

	if len(parts) > 0 {
		lines = append(lines, strings.Join(parts, " · "))
	}

	switch verb {
	case VerbPause:
		lines = append(lines, "The nozzle stays hot and the part stays on the bed. Resuming picks it up again.")
	case VerbResume:
		lines = append(lines, "The print carries on from where it stopped.")
	case VerbReset:
		lines = append(lines, "This is for a printer whose firmware has stopped listening: it says it is "+
			"printing while nothing on it moves. The print on the bed is lost, and so is the material "+
			"already laid down. If the machine is still printing, nothing is sent.")
	default:
		lines = append(lines, "Stopping cannot be undone: the part on the bed is lost and the "+
			"material already laid down with it.")
	}

	return Page{
		Screen: store.ScreenStop,
		Text:   trim(strings.Join(lines, "\n")),
		Keys: keyboard(
			[]telegram.InlineKeyboardButton{
				btn(yes, "sy:"+nonce),
				btn(no, "sn"),
			},
			[]telegram.InlineKeyboardButton{back("fl", "‹ Farm")},
		),
		Device: snapshot.ID,
	}
}

// ---- the prints that ended ----------------------------------------------

// JobsPage draws the last prints that ended, newest first.
func JobsPage(jobs []deviceapi.Job, now time.Time) Page {
	if len(jobs) == 0 {
		return Page{
			Screen: store.ScreenJobs,
			Text:   "No print has ended yet on any printer this module may see.",
			Keys:   keyboard([]telegram.InlineKeyboardButton{back("fl", "‹ Farm")}),
		}
	}

	lines := make([]string, 0, len(jobs)+1)
	lines = append(lines, "Prints that ended")

	for _, job := range jobs {
		lines = append(lines, jobLine(job, now))
	}

	return Page{
		Screen: store.ScreenJobs,
		Text:   trim(strings.Join(lines, "\n")),
		Keys:   keyboard([]telegram.InlineKeyboardButton{back("fl", "‹ Farm")}),
	}
}

// jobLine is one ended print. `unknown` is its own sentence and never "failed".
func jobLine(job deviceapi.Job, now time.Time) string {
	name := jobFileName(job)
	if name == "" {
		name = "a print"
	}

	when := ""

	if job.Ended != nil && !job.Ended.IsZero() {
		when = " · " + age(now.Sub(job.Ended.UTC()))
	}

	switch job.Outcome {
	case "finished":
		line := "✔ " + name + " · finished"

		if job.Ended != nil && !job.Started.IsZero() {
			line += " · " + duration(job.Ended.Sub(job.Started))
		}

		return line + when
	case "failed":
		return fmt.Sprintf("✖ %s · failed · %.0f%% done%s", name, clampPercent(job.Progress), when)
	case "cancelled":
		return fmt.Sprintf("✖ %s · cancelled · %.0f%% done%s", name, clampPercent(job.Progress), when)
	case "unknown", "":
		return fmt.Sprintf("? %s · I don't know how it ended · %.0f%% done%s",
			name, clampPercent(job.Progress), when)
	}

	return "? " + name + " · " + job.Outcome + when
}

// jobFileName is what a person calls one print's file.
func jobFileName(job deviceapi.Job) string {
	for _, held := range []string{job.DisplayName, job.Path} {
		name := strings.TrimSpace(held)
		if slash := strings.LastIndexAny(name, `/\`); slash >= 0 {
			name = name[slash+1:]
		}

		if name != "" {
			return name
		}
	}

	return ""
}

// clampPercent holds a progress to the range a progress can have.
func clampPercent(value float64) float64 {
	switch {
	case value < 0:
		return 0
	case value > 100:
		return 100
	}

	return value
}

// ---- alerts --------------------------------------------------------------

// The two issue reasons the alerts screen reads by name. They are the platform's own
// closed vocabulary rather than this bot's words: `awaiting_operator` means a dialog
// is up and nothing happens until somebody answers it, and `departed` means the
// session ended — which a printer switched off overnight reports, and which is
// nobody's problem.
const (
	reasonAwaitingOperator = events.ReasonAwaitingOperator
	reasonDeparted         = events.ReasonDeparted
)

// AlertsPage is what wants a person right now, across the whole farm, and how loud
// this chat is.
//
// The two halves are deliberately not merged. A dialog up on a machine is somebody
// being asked to walk over and press something. A printer nothing can be heard from
// is a question about the power, the network or the machine being off — and
// `departed` is the ordinary reading for a printer switched off overnight, so it is
// never an alert. A farmer reads the two apart because they call for different
// things.
//
// Every printer under "Needs you" carries the mute this chat already holds for it,
// and a muted one says so and offers the way back. The mute is the store's own: the
// board still draws the printer, and only the notifications stop.
func AlertsPage(farmName string, snapshots []printer.Snapshot, volume string, muted func(deviceID string) bool) Page {
	needs, quiet := alertGroups(snapshots)

	lines := []string{alertHeader(farmName, len(needs), len(quiet))}

	switch {
	case len(snapshots) == 0:
		lines = append(lines, "",
			"This Connect instance shows this module no printers yet, so nothing can be waiting on you.")
	case len(needs) == 0 && len(quiet) == 0:
		lines = append(lines, "",
			"Every printer is reporting and none is waiting on a person.")
	}

	if len(needs) > 0 {
		lines = append(lines, "", "Needs you:")

		for _, snapshot := range needs {
			lines = append(lines, "  "+needsLine(snapshot, muted))
		}
	}

	if len(quiet) > 0 {
		lines = append(lines, "", "Not reporting:")

		for _, snapshot := range quiet {
			lines = append(lines, "  "+quietLine(snapshot))
		}
	}

	lines = append(lines, "", "Alerts in this chat: "+volumeWord(volume)+".", "", volumeSentence(volume))

	rows := make([][]telegram.InlineKeyboardButton, 0, len(needs)+3)

	for _, snapshot := range needs {
		rows = append(rows, []telegram.InlineKeyboardButton{alertMuteKey(snapshot, muted)})
	}

	mark := func(word, value string) telegram.InlineKeyboardButton {
		if value == volume {
			return btn("• "+word, "alv:"+value)
		}

		return btn(word, "alv:"+value)
	}

	rows = append(rows,
		[]telegram.InlineKeyboardButton{
			mark("Everything", store.VolumeAll),
			mark("Errors only", store.VolumeErrors),
			mark("Off", store.VolumeOff),
		},
		[]telegram.InlineKeyboardButton{
			btn("⟳ Refresh", "rf"),
			back("fl", "‹ Farm"),
		},
	)

	return Page{
		Screen: store.ScreenAlerts,
		Text:   trim(strings.Join(lines, "\n")),
		Keys:   keyboard(rows...),
		Shows:  deviceIDs(snapshots),
	}
}

// alertHeader is the first line, and it answers the one question a reader has before
// anything else: is anything waiting on me? It is about alerts and not about a
// setting, so a screen that also holds a volume choice still says from its first line
// whether the farm is quiet.
func alertHeader(farmName string, needs, quiet int) string {
	held := "nothing needs you"

	switch {
	case needs == 1:
		held = "1 printer needs you"
	case needs > 1:
		held = fmt.Sprintf("%d printers need you", needs)
	}

	switch {
	case quiet == 1:
		held += " · 1 not reporting"
	case quiet > 1:
		held += fmt.Sprintf(" · %d not reporting", quiet)
	}

	return farmName + " — " + held + "."
}

// alertGroups splits the farm into what wants a person now and what is not reporting,
// keeping the two apart.
//
// A printer whose issue list carries `awaiting_operator` is the first group whatever
// else is true of it: a dialog is up and nothing moves until somebody answers it. A
// printer whose only complaint is `departed` is never in the first group — switched
// off overnight is not a fault — and it is one of the three things the second group
// is for, beside a session the host says is closed and a reading the staleness rule
// has taken the present tense off.
func alertGroups(snapshots []printer.Snapshot) (needs, quiet []printer.Snapshot) {
	for _, snapshot := range snapshots {
		switch {
		case carriesIssue(snapshot, reasonAwaitingOperator):
			needs = append(needs, snapshot)
		case carriesIssue(snapshot, reasonDeparted), !snapshot.Connected, snapshot.Stale:
			quiet = append(quiet, snapshot)
		}
	}

	return needs, quiet
}

// carriesIssue reports whether a printer's issue list names one reason.
func carriesIssue(snapshot printer.Snapshot, reason string) bool {
	for _, issue := range snapshot.Issues {
		if issue.Reason == reason {
			return true
		}
	}

	return false
}

// needsLine is one printer waiting on a person: its name, the machine's own words for
// what it is waiting for, and whether this chat has muted it.
func needsLine(snapshot printer.Snapshot, muted func(deviceID string) bool) string {
	line := nameOf(snapshot) + " — " + attentionWording(snapshot)

	if muted != nil && muted(snapshot.ID) {
		return line + " · muted in this chat"
	}

	return line
}

// attentionWording is what a printer waiting on a person is waiting for, said in a
// way somebody holding a phone can act on.
//
// The machine's own words win when it sent any; otherwise the code decides, through
// the fault table, and a code the table does not know is carried through with Prusa's
// article for it rather than guessed at. A machine that says nothing at all still reads
// as a dialog, which is what this build said before it read codes.
func attentionWording(snapshot printer.Snapshot) string {
	for _, issue := range snapshot.Issues {
		if issue.Reason != reasonAwaitingOperator {
			continue
		}

		machine := snapshot.Dialogue.Words()
		if machine == "" {
			machine = oneLine(issue.Detail)
		}

		return faults.Sentence(snapshot.Dialogue.Code, machine, snapshot.Dialogue.Buttons)
	}

	// No issue, but the tree carries a dialog: the machine is asking, whatever the
	// host made of it.
	if snapshot.Dialogue.AsksAnything() {
		return faults.Sentence(snapshot.Dialogue.Code, snapshot.Dialogue.Words(), snapshot.Dialogue.Buttons)
	}

	return ""
}

// dialogWording is what the machine says it is waiting on, when the record carried
// its own words. It is shown and never branched on.
func dialogWording(snapshot printer.Snapshot) string {
	return snapshot.Dialogue.Words()
}

// quietLine is one printer nobody can hear from: why, and how long it has been.
func quietLine(snapshot printer.Snapshot) string {
	heard := "never heard from"

	if !snapshot.LastChange.IsZero() {
		heard = "last heard " + age(snapshot.Age)
	}

	switch {
	case carriesIssue(snapshot, reasonDeparted):
		return nameOf(snapshot) + " — departed, switched off or unplugged (" + heard + ")"
	case !snapshot.Connected:
		return nameOf(snapshot) + " — disconnected (" + heard + ")"
	}

	return nameOf(snapshot) + " — gone quiet (" + heard + ")"
}

// alertMuteKey is the one button a printer waiting on a person gets: the mute this
// chat holds for it, or the way to take it back. The name is clipped for the key and
// the callback carries the printer's short id, so neither is long.
func alertMuteKey(snapshot printer.Snapshot, muted func(deviceID string) bool) telegram.InlineKeyboardButton {
	data := "am:" + Code(snapshot.ID)

	if muted != nil && muted(snapshot.ID) {
		return btn("Unmute "+clipText(nameOf(snapshot), 20), data)
	}

	return btn("Mute "+clipText(nameOf(snapshot), 22), data)
}

// volumeWord is one volume as a sentence reads it.
func volumeWord(volume string) string {
	switch volume {
	case store.VolumeErrors:
		return "errors only"
	case store.VolumeOff:
		return "off"
	default:
		return "everything"
	}
}

// volumeSentence is what one volume sends, in the words this screen has always used.
func volumeSentence(volume string) string {
	switch volume {
	case store.VolumeErrors:
		return "A print that failed, one nobody can say the end of, and a printer that needs you."
	case store.VolumeOff:
		return "Nothing is sent here. The board still answers when somebody asks."
	}

	return "A print starting, one ending, and a printer that needs you."
}

// oneLine is text held to one line: a dialog's wording may be several lines on the
// machine's own screen and a list row is one.
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// ---- people --------------------------------------------------------------

// PeoplePage is who is waiting and who is in. It is an admin's screen: the handler
// that calls it has already asked the store whether the person pressing is an admin.
//
// Every row is a person rather than a role: the name Telegram gave, the handle when
// there is one, and the role as a separate word at the end. Where the profile is
// unknown the numeric id stands in its place, because the id is a fact and "admin" is
// not a name.
func PeoplePage(pending []store.Request, people []store.Person) Page {
	lines := make([]string, 0, len(pending)+len(people)+4)

	if len(pending) == 0 {
		lines = append(lines, "Nobody is waiting to be let in.")
	} else {
		lines = append(lines, "Waiting:")

		for _, request := range pending {
			lines = append(lines, "  "+requestLine(request))
		}
	}

	lines = append(lines, "", "In:")

	if len(people) == 0 {
		lines = append(lines, "  nobody yet")
	}

	for _, person := range people {
		lines = append(lines, "  "+personLine(person))
	}

	rows := make([][]telegram.InlineKeyboardButton, 0, len(pending)+len(people)/2+2)

	for _, request := range pending {
		name := clipText(requestName(request), 16)

		rows = append(rows, []telegram.InlineKeyboardButton{
			btn("Let in "+name, fmt.Sprintf("%s:%d", cbLetIn, request.ID)),
			btn("Deny "+name, fmt.Sprintf("%s:%d", cbDeny, request.ID)),
		})
	}

	row := make([]telegram.InlineKeyboardButton, 0, 2)

	for _, person := range people {
		row = append(row, btn(clipText(personName(person), 28), fmt.Sprintf("pm:%d", person.ID)))

		if len(row) == 2 {
			rows = append(rows, row)
			row = make([]telegram.InlineKeyboardButton, 0, 2)
		}
	}

	rows = append(rows, row)
	rows = append(rows, []telegram.InlineKeyboardButton{back("fl", "‹ Farm")})

	return Page{
		Screen: store.ScreenPeople,
		Text:   trim(strings.Join(lines, "\n")),
		Keys:   keyboard(rows...),
	}
}

// PersonPage is one admitted person, with the one thing that can be done to them.
//
// addedBy is what a screen calls whoever let them in, and empty when that person is
// no longer on the list or the removal was made through a route. lastAdmin says the
// removal would leave the farm with nobody who can admit anybody, which the store
// refuses.
func PersonPage(person store.Person, addedBy string, lastAdmin bool) Page {
	lines := []string{personLine(person), "", fmt.Sprintf("id %d", person.ID)}

	if !person.AddedAt.IsZero() {
		when := person.AddedAt.UTC().Format("2 Jan 2006 15:04") + " UTC"

		if held := strings.TrimSpace(addedBy); held != "" {
			lines = append(lines, "let in by "+held+" on "+when)
		} else {
			lines = append(lines, "let in on "+when)
		}
	}

	if lastAdmin {
		lines = append(lines, "This is the last admin, so they cannot be removed: "+
			"a farm with no admin is one nobody can let anybody into again.")
	}

	return Page{
		Screen: store.ScreenPerson,
		Text:   trim(strings.Join(lines, "\n")),
		Keys: keyboard(
			[]telegram.InlineKeyboardButton{
				btn("Remove", fmt.Sprintf("prm:%d", person.ID)),
				back("pp", "‹ People"),
			},
		),
		Person: person.ID,
	}
}

// stateOf reads the state word out of a device record's state tree. It is the value
// the guard's table is keyed by, and it is read live from the record rather than from
// a reading with an age: whether a printer accepts a verb is a fact about now.
func stateOf(device deviceapi.Device) string {
	raw, ok := device.State[printer.PathState]
	if !ok {
		return ""
	}

	var word string

	if err := json.Unmarshal(raw, &word); err != nil {
		return ""
	}

	return strings.TrimSpace(word)
}

// personLine is one person on a list: the name, the handle when Telegram gave one,
// and the role as a separate fact at the end.
func personLine(person store.Person) string {
	return personIdentity(person.Name, person.Username, person.ID) + " · " + roleWord(person)
}

// requestLine is one stranger at the door in the same shape, with waiting where a
// role would be.
func requestLine(request store.Request) string {
	return personIdentity(request.Name, request.Username, request.ID) + " · waiting"
}

// personIdentity is the words a line calls somebody: their name, their handle when
// there is one, and the numeric id where Telegram has given neither. It never answers
// a role word, because a role is what somebody may do and not who they are.
func personIdentity(name, username string, id int64) string {
	parts := make([]string, 0, 2)

	if held := strings.TrimSpace(name); held != "" {
		parts = append(parts, held)
	}

	if held := strings.TrimSpace(username); held != "" {
		parts = append(parts, "@"+held)
	}

	if len(parts) == 0 {
		return fmt.Sprintf("%d", id)
	}

	return strings.Join(parts, " ")
}

// roleWord is a person's role, as the last fact on a line.
func roleWord(person store.Person) string {
	if person.IsAdmin() {
		return "admin"
	}

	return "member"
}

// requestName is what a button calls somebody waiting.
func requestName(request store.Request) string {
	if name := strings.TrimSpace(request.Name); name != "" {
		return name
	}

	return fmt.Sprintf("%d", request.ID)
}

// personName is what a button calls an admitted person: the name for the key, and the
// handle or the id when Telegram has given no name. The handle and the role belong in
// the text lines, where there is room for them.
func personName(person store.Person) string {
	if name := strings.TrimSpace(person.Name); name != "" {
		return name
	}

	if handle := strings.TrimSpace(person.Username); handle != "" {
		return "@" + handle
	}

	return fmt.Sprintf("%d", person.ID)
}

// HelpPage says what this bot is, who may press what, and why a button is
// missing — which is the question a screen that changes with printer state
// creates.
//
// It carries the control grant once, in the help and not on every card: a printer
// whose card shows no verbs says so there, and the reader who wants the whole
// story reads it here. subject is this module's own principal, the one an
// administrator writes the grant for.
func HelpPage(farmName string, guard *Guard, stored bool, subject string) Page {
	lines := []string{
		farmName + " — a Telegram front for the printers this Connect instance shows this module.",
		"",
		"/start   the menu",
		"/fleet   every printer, one line each",
		"/jobs    the last prints that ended",
		"/alerts  what needs you now, and how loud this chat is",
		"/people  who may use this bot (admins only)",
		"/help    this",
		"",
		"Everyone the farm admits may control every printer. An admin may also let somebody " +
			"in and remove them, and only an admin sees the buttons that do it.",
		"",
		"Pause, Resume and Stop appear only when the printer declares the verb and the state " +
			"it is in accepts it — the printer's own table decides, so a button that is not " +
			"there is one the printer would refuse.",
		"",
		"Reset is the last resort, and it appears only on a printer that says it is printing " +
			"while its printed time has stood still for a minute and its nozzle is not being held " +
			"hot: a firmware that has stopped listening. It asks first, because the print is lost.",
		"",
		"Control is a second grant, written per printer. Installing this module gave it reading " +
			"only: the platform will not hand a module the operator role on the organization, so " +
			"an administrator grants control to " + principalOf(subject) + " on each printer whose " +
			"buttons they want, and until then that printer's card shows the printer and no verbs. " +
			"A card that cannot be controlled prints the exact request, with that printer's own id " +
			"already in it, so it can be copied straight out of the chat.",
	}

	if drivers := guard.Drivers(); len(drivers) > 0 {
		lines = append(lines, "The state table this build holds is for the "+strings.Join(drivers, ", ")+
			" driver, read from the server on "+guard.CapturedAt()+".")
	} else {
		lines = append(lines, "This build holds no state table, so no printer gets a control here.")
	}

	lines = append(lines, "",
		"There is no snapshot button. A module cannot be handed a live still from a camera, "+
			"and this build does not read Connect's recorded snapshots, so there is nothing "+
			"for that button to show.")

	if !stored {
		lines = append(lines, "",
			"This install has no writable directory, so nobody can be let in and the board is a "+
				"new message each time instead of one that edits itself.")
	}

	return Page{
		Screen: store.ScreenHelp,
		Text:   trim(strings.Join(lines, "\n")),
		Keys:   keyboard([]telegram.InlineKeyboardButton{back("fl", "‹ Farm")}),
	}
}

// principalOf names this module's own principal in a sentence, and says what it is
// when the caller did not hand one over: a reader who is told to grant access to
// nothing has been told nothing.
func principalOf(subject string) string {
	if held := strings.TrimSpace(subject); held != "" {
		return held
	}

	return "this module's own principal"
}

// ---- words ---------------------------------------------------------------

// LineWidth is the most one printer's line carries before detail is dropped: a phone
// shows about that much without wrapping the line, and a board whose lines wrap is a
// board nobody reads down.
const LineWidth = 120

// separator sits between the facts of one line.
const separator = " · "

// unknownWord is what a line says for a machine that published no state word this
// build can read. It is a word rather than nothing, because nothing is the reading
// this board was fixed to stop giving.
const unknownWord = "unknown"

// stateWord is the word a line opens with: the token the machine published, exactly
// as it published it, and "unknown" for a printer that published none.
//
// It is upper case because it is the machine's own token and not a word in a
// sentence: BUSY is what the printer says, and a reader who has seen it on the
// machine's screen recognises it there. The branches that draw a running print keep
// the lower case words this board has always used, in the sentences they are part of.
func stateWord(snapshot printer.Snapshot) string {
	word := snapshot.Word()
	if !word.Known {
		return unknownWord
	}

	if held := strings.TrimSpace(word.Value); held != "" {
		return held
	}

	return unknownWord
}

// holdTogether appends detail to a line while the line stays within LineWidth.
//
// Only detail is dropped, and it is dropped from the end, where the weakest fact
// sits. The name and the state word are what the line is for: a name long enough to
// fill the width keeps both and says nothing else, rather than losing the word that
// says whether the machine is printing.
func holdTogether(head string, parts []string) string {
	line := head

	for _, part := range parts {
		if part == "" {
			continue
		}

		if len([]rune(line))+len([]rune(separator))+len([]rune(part)) > LineWidth {
			break
		}

		line += separator + part
	}

	return line
}

// trim holds one message to what Telegram carries, and says so rather than
// letting the call be refused.
func trim(text string) string {
	if len([]rune(text)) <= telegram.MaxText {
		return text
	}

	return string([]rune(text)[:telegram.MaxText-2]) + "\n…"
}
