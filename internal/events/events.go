// Package events follows the durable events the platform pushes to a module:
// one frame per print beginning, one per print ending, and the frames that say
// what a printer is waiting on and whether it has left.
//
// # Why this package exists beside internal/printer
//
// The platform has two lanes, and they carry different halves of the truth.
// Telemetry — /job/progress, temperatures — is conflated, at-most-once and never
// stored; internal/printer folds it into a reading with an age. The `state` lane
// is durable and replayable: `com.prusa.connect.device.job.started` and
// `…job.settled` are published once per print and carry a resumable cursor, so a
// print that began while this module was restarting is still known to have
// begun. Deriving those transitions from a poll would be a module inventing a
// fact the platform already published properly — and it would announce a print
// the first time a poll saw it, which is a different thing from a print
// starting.
//
// # What it will not do
//
//   - It does not replay history. A start with no cursor begins at the head of
//     the stream, and a window that says continuity is gone (`Resync`) is
//     answered with one catch-up line from job history rather than a burst of
//     old prints dressed as news.
//   - It does not announce anything twice. Every announced frame is recorded
//     against its device and job id in the module's store, so a resumed stream,
//     a restart and a doubled window all fold into one message.
//   - It does not decide whether anybody hears about it. The sink is
//     internal/notify's table, and this package answers what happened.
package events

import (
	"context"
	"encoding/json"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/event"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
)

// Kind is one event type this package follows. The spellings are the platform's
// own, so a log line and a subscription filter read the same word.
type Kind string

// The durable types. They are the whole of what this module subscribes to on
// the state lane; anything else the host publishes is not this module's
// business and is left on the stream.
const (
	// JobStarted is a print beginning on a printer.
	JobStarted Kind = "job.started"
	// JobSettled is a print ending, with how it ended.
	JobSettled Kind = "job.settled"
	// IssuesChanged is the printer's whole issue list and the dialog it waits
	// on, published only when either changes.
	IssuesChanged Kind = "issues.changed"
	// RecordChanged is the stored record moving: connected, retired, tags.
	RecordChanged Kind = "record.changed"
)

// Types is the subscription filter this package asks for, spelled as the host
// spells them.
//
//nolint:gochecknoglobals // a closed list read when the subscription opens.
var Types = []string{
	event.TypeDeviceJobStarted,
	event.TypeDeviceJobSettled,
	event.TypeDeviceIssuesChanged,
	event.TypeDeviceRecordChanged,
}

// Outcome is how a print ended, in the platform's closed set.
type Outcome string

// The four outcomes. `Unknown` is a print that stopped without the machine
// saying why — a power cut looks exactly like this — and it is never rendered as
// a failure: "I don't know how it ended" and "it failed" are different
// sentences and only one of them is true.
const (
	OutcomeFinished  Outcome = "finished"
	OutcomeFailed    Outcome = "failed"
	OutcomeCancelled Outcome = "cancelled"
	OutcomeUnknown   Outcome = "unknown"
)

// Dialog is what a printer is waiting on a person for, as `issues.changed`
// carries it. The buttons are the machine's own labels, in the machine's order.
type Dialog struct {
	Code    string   `json:"code,omitempty"`
	Title   string   `json:"title,omitempty"`
	Text    string   `json:"text,omitempty"`
	Buttons []string `json:"buttons,omitempty"`
}

// The closed issue reasons this package branches on. Everything else the host
// reports is carried and shown when the machine said something, but only these
// two decide anything here.
const (
	// ReasonAwaitingOperator means a dialog is up and a person has to answer
	// it. It is the one reason that is an alert.
	ReasonAwaitingOperator = "awaiting_operator"
	// ReasonDeparted means the session ended — a printer switched off
	// overnight reads this way, and it is not a fault. It never becomes a
	// message.
	ReasonDeparted = "departed"
)

// Event is one durable frame, decoded into the words this module uses.
//
// Every field is optional in the sense that the frame that did not carry it
// leaves it empty, and an empty field is "the machine said nothing" rather than
// a zero reading.
type Event struct {
	// Kind is which frame this is.
	Kind Kind
	// DeviceID is the printer the frame is about, read from its origin.
	DeviceID string
	// Name is the printer's name when this module knows it.
	Name string
	// At is when the host published the frame.
	At time.Time

	// JobID is the print, for the two job frames.
	JobID string
	// File is what a person calls the file: the name the machine shows, or the
	// last element of the path.
	File string
	// Outcome is how a print ended, for a settled frame.
	Outcome Outcome
	// MachineState is the machine's own last word for the print.
	MachineState string
	// Progress is the last percentage the machine reported, and ProgressKnown
	// separates "zero" from "said nothing".
	Progress      float64
	ProgressKnown bool
	// Printing is the machine's own count of how long it printed.
	Printing      time.Duration
	PrintingKnown bool
	// Filament is how much filament the machine says the print used. Absent
	// means unknown and never zero.
	Filament      float64
	FilamentKnown bool

	// Issues is the printer's whole issue list, worst first, for an
	// issues.changed frame.
	Issues []Issue
	// Dialog is what it waits on a person for, and nil when it waits for
	// nothing.
	Dialog *Dialog

	// Connected and Retired are the record facts a record.changed frame
	// carries.
	Connected bool
	Retired   bool
	// Changed names the fields that moved.
	Changed []string
}

// Issue is one thing the host found wrong, as the device listing carries it.
type Issue struct {
	Reason   string `json:"reason"`
	Severity string `json:"severity"`
	Detail   string `json:"detail,omitempty"`
}

// Worst returns the most serious issue, which is the first the host listed.
func (e Event) Worst() (Issue, bool) {
	if len(e.Issues) == 0 {
		return Issue{}, false
	}

	return e.Issues[0], true
}

// NeedsPerson reports whether this issues frame is the one that means a human
// is required: a dialog is up. A printer that merely went quiet, departed or
// dropped frames is not this.
func (e Event) NeedsPerson() bool {
	for _, issue := range e.Issues {
		if issue.Reason == ReasonAwaitingOperator && issue.Severity == "error" {
			return true
		}
	}

	return e.Dialog != nil
}

// envelope is the CloudEvents shell, with only the attributes this package
// reads.
type envelope struct {
	ID     string          `json:"id"`
	Source string          `json:"source"`
	Type   string          `json:"type"`
	Time   time.Time       `json:"time"`
	Data   json.RawMessage `json:"data"`
}

// decoded is one frame read as far as its own type goes.
func decode(frame json.RawMessage) (Event, bool) {
	var shell envelope

	if err := json.Unmarshal(frame, &shell); err != nil {
		return Event{}, false
	}

	id, ok := printer.DeviceOf(shell.Source)
	if !ok {
		return Event{}, false
	}

	held := Event{DeviceID: id, At: shell.Time.UTC()}

	switch shell.Type {
	case event.TypeDeviceJobStarted:
		held.Kind = JobStarted

		var data event.JobStarted
		if err := json.Unmarshal(shell.Data, &data); err != nil {
			return Event{}, false
		}

		held.JobID = data.JobID
		held.File = fileName(data.DisplayName, data.Path)
		if !data.Started.IsZero() {
			held.At = data.Started.UTC()
		}
	case event.TypeDeviceJobSettled:
		held.Kind = JobSettled

		var data event.JobSettled
		if err := json.Unmarshal(shell.Data, &data); err != nil {
			return Event{}, false
		}

		held.JobID = data.JobID
		held.File = fileName(data.DisplayName, data.Path)
		held.Outcome = Outcome(data.Outcome)
		held.MachineState = data.MachineState
		// The settled payload always carries the last progress, so it is a
		// reading even when it is zero.
		held.Progress, held.ProgressKnown = data.Progress, true
		held.Printing, held.PrintingKnown = time.Duration(data.TimePrintingS)*time.Second, data.TimePrintingKnown
		held.Filament, held.FilamentKnown = data.FilamentUsedMM, data.FilamentUsedKnown
	case event.TypeDeviceIssuesChanged:
		held.Kind = IssuesChanged

		var data struct {
			Issues []Issue `json:"issues"`
			Dialog *Dialog `json:"dialog"`
		}
		if err := json.Unmarshal(shell.Data, &data); err != nil {
			return Event{}, false
		}

		held.Issues, held.Dialog = data.Issues, data.Dialog
	case event.TypeDeviceRecordChanged:
		held.Kind = RecordChanged

		var data struct {
			Name      string   `json:"name"`
			Connected bool     `json:"connected"`
			Retired   bool     `json:"retired"`
			Changed   []string `json:"changed"`
		}
		if err := json.Unmarshal(shell.Data, &data); err != nil {
			return Event{}, false
		}

		held.Name, held.Connected, held.Retired = data.Name, data.Connected, data.Retired
		held.Changed = data.Changed
	default:
		return Event{}, false
	}

	return held, true
}

// fileName is what a person calls the file: the machine's own display name,
// which is the name it shortened for its screen, and otherwise the last
// element of the path. A farm's chat does not need somebody's directory layout.
func fileName(display, stored string) string {
	for _, held := range []string{display, stored} {
		if name := strings.TrimSpace(path.Base(strings.TrimSpace(held))); name != "" && name != "." && name != "/" {
			return name
		}
	}

	return ""
}

// Cursor is where the subscription resumes from. *store.Store satisfies it.
type Cursor interface {
	Cursor() string
	SetCursor(cursor string) error
	WasAnnounced(deviceID, jobID, kind string) bool
	NoteAnnounced(deviceID, jobID, kind string) error
}

// Options is how a watcher is built.
type Options struct {
	// WindowMS is the coalescing window asked of the bus. Zero takes
	// DefaultWindowMS.
	WindowMS int
	// Logf takes one line per transition. Nil logs nothing.
	Logf func(format string, args ...any)
	// Name answers what this module calls a printer, and false for one it has
	// not read yet.
	Name func(deviceID string) (string, bool)
	// Seen answers the moment the module last knew the fleet was reconciled,
	// which is where the one catch-up read starts. Nil starts it at CatchUpWindow
	// before now.
	Seen func() time.Time
}

// DefaultWindowMS is the coalescing window a watcher asks for when a caller
// names none. A state frame is once per print, so the window only decides how
// long one waits to be handed it.
const DefaultWindowMS = 1000

// CatchUpWindow is how far back the one catch-up read looks when the store holds
// no reconciled moment at all — a first start that lost continuity before it
// ever wrote one. A day is the window the platform keeps updates for, and it is
// a bound rather than a promise: the read reports what it finds.
const CatchUpWindow = 24 * time.Hour

// Sink takes one durable event that nobody has announced yet.
type Sink func(Event)

// Resync is what a window that lost continuity calls, with the moment the
// module last knew the fleet was reconciled and the moment it noticed.
type Resync func(ctx context.Context, from, to time.Time)

// Watcher follows the state lane until its context ends.
type Watcher struct {
	conn   busapi.Opener
	cursor Cursor
	sink   Sink
	resync Resync
	seen   func() time.Time
	now    func() time.Time
	logf   func(format string, args ...any)
	name   func(deviceID string) (string, bool)
	window int

	mu      sync.Mutex
	windows int
	events  int
	lastErr string
}

// NewWatcher builds one watcher over a session, a cursor store and a sink.
func NewWatcher(conn busapi.Opener, cursor Cursor, sink Sink, resync Resync, options Options) *Watcher {
	if options.WindowMS <= 0 {
		options.WindowMS = DefaultWindowMS
	}

	if options.Logf == nil {
		options.Logf = func(string, ...any) {}
	}

	if options.Name == nil {
		options.Name = func(string) (string, bool) { return "", false }
	}

	return &Watcher{
		conn:   conn,
		cursor: cursor,
		sink:   sink,
		resync: resync,
		seen:   options.Seen,
		now:    time.Now,
		logf:   options.Logf,
		name:   options.Name,
		window: options.WindowMS,
	}
}

// Run follows the stream until ctx ends, opening it again after the host ends
// it.
//
// The first subscription carries the cursor the store holds, so a restart
// resumes rather than replaying, and an empty cursor starts at the head — which
// is what a first start wants: a job already on the bed is not news.
func (w *Watcher) Run(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}

		params := busapi.SubscribeParams{
			Types:      Types,
			IntervalMS: w.window,
			Resume:     w.resume(),
		}

		err := busapi.Subscribe(ctx, w.conn, params, w.fold)

		if ctx.Err() != nil {
			return
		}

		if err != nil {
			w.logf("the event stream ended: %v", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// resume is the cursor to ask for.
func (w *Watcher) resume() string {
	if w.cursor == nil {
		return ""
	}

	return w.cursor.Cursor()
}

// fold applies one window.
//
// It runs on the goroutine reading the stream, so it does no I/O beyond the
// store write that records a cursor, and it never waits on a message being sent:
// the sink hands its work to a queue.
func (w *Watcher) fold(window busapi.Window) error {
	w.mu.Lock()
	w.windows++
	w.mu.Unlock()

	if window.Resync {
		w.caughtUp(window)
	}

	for _, frame := range window.Events {
		held, ok := decode(frame)
		if !ok {
			continue
		}

		if name, known := w.name(held.DeviceID); known {
			held.Name = name
		}

		if window.Resync {
			// Continuity is gone, so this window is not news: one catch-up
			// line covers the gap and every frame here is recorded as already
			// said so a resumed stream does not repeat it either.
			w.note(held)

			continue
		}

		if w.said(held) {
			continue
		}

		w.mu.Lock()
		w.events++
		w.mu.Unlock()

		if w.sink != nil {
			w.sink(held)
		}

		w.note(held)
	}

	// The place is kept whenever the window carried something, whether or not it
	// was news: a replayed window whose frames this module has already announced
	// is still a window the next start should not have to read again.
	if len(window.Events) > 0 || window.Resync {
		w.keep(window.Cursor)
	}

	return nil
}

// caughtUp answers a window that lost continuity with the one catch-up read.
func (w *Watcher) caughtUp(window busapi.Window) {
	if w.resync == nil {
		return
	}

	to := w.now()

	from := to.Add(-CatchUpWindow)
	if known := w.seenAt(); !known.IsZero() {
		from = known
	}

	w.logf("the event stream lost continuity; reconciling against job history since %s", from.Format(time.RFC3339))

	w.resync(context.Background(), from, to)
}

// said reports whether this frame has already been announced.
func (w *Watcher) said(held Event) bool {
	if w.cursor == nil {
		return false
	}

	return w.cursor.WasAnnounced(held.DeviceID, held.JobID, string(held.Kind))
}

// note records one frame as announced, so a replay is silent.
func (w *Watcher) note(held Event) {
	if w.cursor == nil || held.JobID == "" {
		return
	}

	if err := w.cursor.NoteAnnounced(held.DeviceID, held.JobID, string(held.Kind)); err != nil {
		w.logf("the announced list could not be saved: %v", err)
	}
}

// keep records where the stream has reached.
func (w *Watcher) keep(cursor string) {
	if w.cursor == nil || cursor == "" || cursor == w.cursor.Cursor() {
		return
	}

	if err := w.cursor.SetCursor(cursor); err != nil {
		w.logf("the event cursor could not be saved: %v", err)
	}
}

// seenAt is the moment the module last knew the fleet was reconciled.
func (w *Watcher) seenAt() time.Time {
	if w.seen == nil {
		return time.Time{}
	}

	return w.seen()
}

// Counts is what the status route says about this watcher.
func (w *Watcher) Counts() Counts {
	w.mu.Lock()
	defer w.mu.Unlock()

	return Counts{Windows: w.windows, Events: w.events}
}

// Counts is how much of the stream this process has read.
type Counts struct {
	Windows int `json:"windows"`
	Events  int `json:"events"`
}
