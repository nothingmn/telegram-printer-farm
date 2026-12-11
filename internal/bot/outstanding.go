package bot

import (
	"strings"
	"sync"
	"time"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
)

// The two windows this process keeps about the commands it sends.
const (
	// WaitTTL is how long a command the printer has not been seen to act on is drawn
	// on a card. Five minutes is long enough for a firmware to come back from a stop
	// it took badly — the operator's own machine sat on PRINTING for minutes and then
	// settled by itself — and short enough that a card cannot carry last night's wait
	// for ever.
	WaitTTL = 5 * time.Minute

	// WedgeWindow is the span over which a print's printed time has to have stood
	// still before the card offers [Reset]. A print that is printing adds a second to
	// that clock every second, so a whole minute of it not moving is a minute of the
	// machine not printing whatever its state word says.
	WedgeWindow = 60 * time.Second
)

// Facts is what this process remembers about one printer at the moment its card is
// drawn: the command still waiting to be seen answered, and whether the machine looks
// wedged.
type Facts struct {
	// Wait is the line a card carries while a command it sent has not been seen to
	// land, such as "waiting for Hermes MK4 to stop…", and empty when nothing is
	// outstanding.
	Wait string

	// Stuck reports that the machine is printing by its own word, with a print whose
	// printed time has not moved for WedgeWindow and a nozzle that is not being held
	// hot.
	Stuck bool
}

// Outstanding is what this process remembers about the commands it has sent and the
// readings it took around them.
//
// It is process-local and deliberately not in the store. A restart with a command
// outstanding says nothing rather than inventing a wait out of a file, and the module
// that comes back reads the printer's own word like any other — which is the honest
// thing to draw, because the wait exists to explain a press that has not landed yet in
// this process's own conversation.
type Outstanding struct {
	mu sync.Mutex

	// waiting is the command each printer was last sent and not seen to answer.
	waiting map[string]waiting

	// printed is the first reading of each printer's printed time since that time
	// last moved, which is what tells a wedged print from a slow one.
	printed map[string]sample
}

// waiting is one command a printer has not been seen to act on: the verb, the state
// word it was sent from, and when it was sent.
type waiting struct {
	verb string
	from string
	at   time.Time
}

// sample is one printer's printed time and the first moment it was seen at that value.
// The moment is kept until the printed time moves, so the span it measures does not
// depend on how often a card or the scanner happens to look.
type sample struct {
	printed time.Duration
	at      time.Time
}

// NewOutstanding builds the empty memory. Nothing is read from disk, because nothing
// about it is written to disk.
func NewOutstanding() *Outstanding {
	return &Outstanding{waiting: map[string]waiting{}, printed: map[string]sample{}}
}

// Note records that one verb has been sent to a printer that was in one state word.
//
// The state word is kept because it is what the wait is checked against: the printer
// answering means its word has moved, whatever it moved to, and nothing else in the
// record has to be compared.
func (o *Outstanding) Note(deviceID, verb, from string, at time.Time) {
	if o == nil || deviceID == "" {
		return
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	o.waiting[deviceID] = waiting{verb: verb, from: strings.TrimSpace(from), at: at.UTC()}
}

// Done forgets the command outstanding for one printer, which is what seeing its state
// word move is.
func (o *Outstanding) Done(deviceID string) {
	if o == nil || deviceID == "" {
		return
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	delete(o.waiting, deviceID)
}

// Facts answers what a card about one printer says and offers, and records the reading
// it was drawn from on the way.
//
// Recording the reading here is deliberate: a card is where a printer's job and this
// module's own memory of it meet, and "this print is wedged" is a claim that can only
// be made by comparing two of those moments. The repaint scanner calls this too, so a
// card is not the only witness and a machine nobody has open is still watched.
func (o *Outstanding) Facts(snapshot printer.Snapshot, at time.Time) Facts {
	if o == nil {
		return Facts{}
	}

	at = at.UTC()

	o.mu.Lock()
	defer o.mu.Unlock()

	o.keepSample(snapshot, at)

	return Facts{Wait: o.waitLine(snapshot, at), Stuck: o.stuck(snapshot, at)}
}

// keepSample writes down the printed time this reading carries, and keeps the first
// moment it was seen at that value: a number that has not moved is compared with when
// it was first seen not moving, not with the last look.
func (o *Outstanding) keepSample(snapshot printer.Snapshot, at time.Time) {
	printed := snapshot.Job.Printing
	if !printed.Known {
		delete(o.printed, snapshot.ID)

		return
	}

	if held, kept := o.printed[snapshot.ID]; kept && held.printed == printed.Value {
		return
	}

	o.printed[snapshot.ID] = sample{printed: printed.Value, at: at}
}

// waitLine is the line a card carries while a command it sent has not been seen to
// land, and empty once the printer's own word has moved off the state it was sent from
// — whatever it moved to, including a word this build has no reading of.
func (o *Outstanding) waitLine(snapshot printer.Snapshot, at time.Time) string {
	held, outstanding := o.waiting[snapshot.ID]
	if !outstanding {
		return ""
	}

	if word := snapshot.Word(); word.Known && !sameWord(word.Value, held.from) {
		delete(o.waiting, snapshot.ID)

		return ""
	}

	if at.Sub(held.at) >= WaitTTL {
		delete(o.waiting, snapshot.ID)

		return ""
	}

	return "waiting for " + nameOf(snapshot) + " to " + verbInSentence(held.verb) + "…"
}

// stuck reports a printer that looks wedged: its own word says it is printing, the job
// it reports carries a progress and a printed time, that printed time has stood still
// for WedgeWindow, and the nozzle is not being held hot.
//
// The nozzle matters because a machine whose head is still being driven is a machine
// that is doing something, and one that has dropped its target in the middle of a print
// is the shape this farm's firmware took when a stop during a filament change left it
// saying PRINTING with everything around it frozen.
//
// A stale reading is not a reason to withhold the key. A wedged print is a print whose
// tree has stopped moving, so staleness is what the defect looks like from here rather
// than an argument against acting on it; a disconnected printer is different, because
// nothing could be sent to it, and that is the one condition here that is not about
// the machine's own numbers.
func (o *Outstanding) stuck(snapshot printer.Snapshot, at time.Time) bool {
	if !snapshot.Connected {
		return false
	}

	// A verb this module sent, which the host accepted, and which the printer has not acted on
	// after the wedge window, is the same stuck machine seen from the other side. The operator
	// pressed Resume twice, the host answered OK both times, and the printer stayed paused with no
	// way out offered but Stop.
	if held, waiting := o.waiting[snapshot.ID]; waiting && at.Sub(held.at) >= WedgeWindow {
		return true
	}

	word := snapshot.Word()
	if !word.Known || !sameWord(word.Value, printer.StatePrinting) {
		return false
	}

	if !snapshot.Job.Progress.Known || !snapshot.Job.Printing.Known {
		return false
	}

	if target := snapshot.Nozzle.Target; target.Known && target.Value > 0 {
		return false
	}

	held, kept := o.printed[snapshot.ID]

	return kept && held.printed == snapshot.Job.Printing.Value && at.Sub(held.at) >= WedgeWindow
}

// sameWord compares a state word the printer published with the one a verb was sent
// from, ignoring the case a driver may not keep.
func sameWord(held, from string) bool {
	return strings.EqualFold(strings.TrimSpace(held), strings.TrimSpace(from))
}
