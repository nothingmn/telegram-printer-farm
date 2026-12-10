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
	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Page is one screen: what it says, what it offers, and which printer or person
// it is about.
//
// A screen is never posted twice. Its fields are what the board remembers when
// it edits this chat's one message, so a Refresh redraws the screen that is
// already there rather than starting over.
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
func FleetPage(farmName string, snapshots []printer.Snapshot, at time.Time) Page {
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

		lines = append(lines, fleetLine(snapshot, at))
	}

	header := fmt.Sprintf("%s · %d of %s reporting · %s",
		farmName, reporting, plural(len(snapshots), "printer"), at.UTC().Format("15:04")+" UTC")

	text := header + "\n" + strings.Join(lines, "\n")

	return Page{
		Screen: store.ScreenFleet,
		Text:   trim(text),
		Keys:   fleetKeys(snapshots),
	}
}

// fleetLine is one printer's line: its name, then what it is doing or why it
// cannot say.
func fleetLine(snapshot printer.Snapshot, at time.Time) string {
	name := nameOf(snapshot)

	switch {
	case !snapshot.Connected:
		return name + " — not reporting (" + duration(snapshot.Age) + ")"
	case snapshot.Stale:
		return name + " — not reporting (" + duration(snapshot.Age) + ")"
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

	return name + " — " + wordOf(snapshot)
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
func CardPage(snapshot printer.Snapshot, device deviceapi.Device, guard *Guard, controls Controls) Page {
	name := nameOf(snapshot)
	state := strings.ToLower(strings.TrimSpace(stateOf(device)))

	header := name + " — " + state

	lines := []string{header}

	if detail := cardDetail(snapshot); detail != "" {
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

	if controls.Offers() {
		rows = append(rows, cardActions(snapshot, device, guard))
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

// cardDetail is the job line: the file, the material, how far it has got and how
// long is left — each only when the reading is live.
func cardDetail(snapshot printer.Snapshot) string {
	parts := make([]string, 0, 4)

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

	if len(parts) == 0 {
		return ""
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
func cardActions(snapshot printer.Snapshot, device deviceapi.Device, guard *Guard) []telegram.InlineKeyboardButton {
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
			btn("Let in "+name, fmt.Sprintf("lt:%d", request.ID)),
			btn("Deny "+name, fmt.Sprintf("dn:%d", request.ID)),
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

// trim holds one message to what Telegram carries, and says so rather than
// letting the call be refused.
func trim(text string) string {
	if len([]rune(text)) <= telegram.MaxText {
		return text
	}

	return string([]rune(text)[:telegram.MaxText-2]) + "\n…"
}
