package bot

import (
	"math"
	"strings"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/faults"
	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// What a screen may draw from memory, and for how long.
const (
	// RememberedFor is how long a remembered print may be drawn beside a state
	// word. Half an hour is long enough to cover a filament change, a sheet
	// question or a nozzle swap a person walked away from, and short enough that a
	// machine which finished something before lunch is not described as if the
	// print were still the news.
	RememberedFor = 30 * time.Minute

	// FilamentChangeFor is how long this module's own record of asking for a
	// filament change may explain a busy printer. A change of filament takes a few
	// minutes and a person may take longer; a quarter of an hour is past any of it,
	// so a printer still busy after that is busy with something this module cannot
	// name and does not.
	FilamentChangeFor = 15 * time.Minute

	// memoryRefresh is the most often one row is rewritten while the print it
	// describes is on the bed. A store write is the whole document, and the age a
	// line draws is in minutes, so a row refreshed once a minute is as fresh as the
	// words it produces; rewriting it on every scan would be a file written every
	// ten seconds for a line that had not moved.
	memoryRefresh = time.Minute
)

// Recall answers what this module remembers about one printer, and false for one it
// remembers nothing about.
//
// A screen takes one of these rather than the store: a page is then built from the
// readings and one small function, which is what lets a test hand it a memory it
// wrote and lets a module with no writable directory draw a board at all.
type Recall func(deviceID string) (store.Memory, bool)

// recallOf answers the memory a document holds.
func recallOf(doc store.Document) Recall {
	return func(deviceID string) (store.Memory, bool) { return doc.MemoryFor(deviceID) }
}

// remember asks one Recall, and tolerates a screen built with none: a module the
// operator granted no directory remembers nothing, and its screens say only what the
// printers are publishing now.
func remember(recall Recall, deviceID string) (store.Memory, bool) {
	if recall == nil {
		return store.Memory{}, false
	}

	return recall(deviceID)
}

// printOnTheBed reports whether the printer has told this module about a print it is
// running: a file, a progress or a remaining time, in a state that keeps a job.
//
// The state word alone is not enough, and reading it as one is the mistake this
// function exists to stop. BUSY covers heating, mesh levelling, calibration and a
// filament change, and the machine publishes no /job path at all while it does any
// of them — so a line that took BUSY for "a print is running" would claim a job the
// printer never mentioned.
func printOnTheBed(snapshot printer.Snapshot) bool {
	job := snapshot.Job
	if !job.Live || !job.Running.Known || !job.Running.Value {
		return false
	}

	return job.Display.Known || job.Path.Known || job.Progress.Known
}

// memories answers the rows this module should hold, given the rows it holds now and
// the fleet as it has just been read, and whether that is any different.
//
// It is pure, and it takes the held rows rather than a store, so the one rule with a
// subtlety in it — a row is rewritten when it has something new to say and not on
// every scan — can be tested without a file. A printer the module has never seen
// printing gets no row; a row whose printer is no longer in the fleet is dropped,
// unless the fleet has not been read at all, which is a start and not an empty farm.
func memories(snapshots []printer.Snapshot, held []store.Memory, at time.Time) ([]store.Memory, bool) {
	next := append([]store.Memory(nil), held...)
	changed := false

	for _, snapshot := range snapshots {
		if !printOnTheBed(snapshot) {
			continue
		}

		seen := memoryOf(snapshot, at)
		index := memoryIndex(next, snapshot.ID)

		if index < 0 {
			next = append(next, seen)
			changed = true

			continue
		}

		if !memoryMoved(next[index], seen, at) {
			continue
		}

		// What this module itself asked for outlives the print it was asked during:
		// a change of filament is asked for at the end of one print and carried out
		// across the start of the next.
		seen.AskedFilament = next[index].AskedFilament
		next[index] = seen
		changed = true
	}

	if len(snapshots) > 0 {
		kept := next[:0]

		for _, row := range next {
			if _, stillThere := find(row.DeviceID, snapshots); !stillThere {
				changed = true

				continue
			}

			kept = append(kept, row)
		}

		next = kept
	}

	if len(next) > store.MaxMemory {
		next = next[len(next)-store.MaxMemory:]
		changed = true
	}

	return next, changed
}

// memoryOf is one printer's row as the reading stands now.
//
// The progress is stored rounded to the whole percent the screens draw. Keeping the
// machine's decimals would make every scan a difference worth writing down, for a
// line that says 47 either way.
func memoryOf(snapshot printer.Snapshot, at time.Time) store.Memory {
	row := store.Memory{DeviceID: snapshot.ID, File: jobFile(snapshot), SeenAt: at.UTC()}

	if progress := snapshot.Job.Progress; progress.Known {
		whole := math.Round(clampPercent(progress.Value))
		row.Progress = &whole
	}

	if printing := snapshot.Job.Printing; printing.Known && printing.Value > 0 {
		row.Printing = int64(printing.Value / time.Second)
	}

	return row
}

// memoryMoved reports whether a fresh reading says something the row does not: a
// different file, a different whole percent, or a row old enough that its age is no
// longer the age a line would draw.
func memoryMoved(held, seen store.Memory, at time.Time) bool {
	if held.File != seen.File || !sameProgress(held.Progress, seen.Progress) {
		return true
	}

	return at.Sub(held.SeenAt) >= memoryRefresh
}

// sameProgress compares two optional percents, and answers true for two absences.
func sameProgress(held, seen *float64) bool {
	switch {
	case held == nil && seen == nil:
		return true
	case held == nil || seen == nil:
		return false
	}

	return *held == *seen
}

// memoryIndex is one printer's row in a list, or -1 for one it does not hold.
func memoryIndex(rows []store.Memory, deviceID string) int {
	for index, row := range rows {
		if row.DeviceID == deviceID {
			return index
		}
	}

	return -1
}

// namesFilamentChange reports whether one dialog answer asks for a change of
// filament: the button's own words when they name it, and the fault's code when the
// button is the bare "Change" this firmware offers on the filament question.
//
// Both halves are needed and neither one is a guess. A label alone is not enough — an
// MK4's filament question offers "Change", "Ok" and "Abort", and other dialogs offer
// a Change of their own — and a code alone is not enough either, because the same
// question offers "Ok", which keeps the filament already in the machine. The pair is
// this module's own record that a person asked for a change and the machine took it.
func namesFilamentChange(label, code string) bool {
	named := false
	change := false

	for _, word := range strings.Fields(strings.ToLower(label)) {
		switch word {
		case "filament":
			named = true
		case "change", "load", "unload", "replace":
			change = true
		}
	}

	if named && change {
		return true
	}

	return change && faults.AsksForFilament(code)
}
