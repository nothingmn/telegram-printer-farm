package printer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
)

// What a Feed does when a caller leaves the timing unset.
const (
	// DefaultReadEvery is how often the fleet is read when a caller sets no
	// interval. The read is what carries Connected, Retired and the issues —
	// none of those arrives on the telemetry lane — and it is also the whole
	// fleet in one call, so a farm of ten printers costs one host call every
	// fifteen seconds rather than ten.
	DefaultReadEvery = 15 * time.Second

	// DefaultWindowMS is the coalescing window asked of the bus when a caller
	// names none. The host's floor is 100ms and its ceiling is 10s
	// (busapi.MinIntervalMS, busapi.MaxIntervalMS), and a printing printer
	// publishes a burst every two seconds: one second folds each burst into one
	// window without holding a value back long enough to matter.
	DefaultWindowMS = 1000
)

const (
	// readTimeout bounds one fleet read. The host's own deadline on a call into
	// this module is 10s, and a read that outlived that would be a read whose
	// answer nobody was waiting for. A read that fails changes nothing, so the
	// snapshots age rather than lie.
	readTimeout = 5 * time.Second

	// resubscribeDelay is how long a Feed waits before following the stream
	// again after the host ended the subscription. The host ends one routinely
	// — a queue overflow, a resume it could not honour, a grant recomputed — and
	// a module that exited on that would be a module that never came back.
	resubscribeDelay = time.Second

	// problemsBuffer bounds the problems a caller may be slow to read. A full
	// buffer drops the newest problem rather than making the stream wait for a
	// consumer.
	problemsBuffer = 16

	// maxPages bounds one fleet read. A page carries MaxPageLimit devices, so
	// this is five thousand printers: past that the feed stops paging and the
	// rest wait for a later read, because a module with a memory budget has no
	// business holding an unbounded fleet.
	maxPages = 20
)

// The refusals a Feed reports about how it was built, as opposed to what the
// host said. They are found at startup rather than at the first call.
var (
	// ErrNoSession reports a Feed built without the host session or without the
	// fleet client: there is nothing to subscribe on and nothing to read.
	ErrNoSession = errors.New("printer: the feed has no host session")
)

// Devices is the one read this package makes of the host's fleet.
// *deviceapi.Client satisfies it.
type Devices interface {
	List(ctx context.Context, params deviceapi.ListParams) (deviceapi.Page, error)
}

// Options is what a Feed needs beyond the session and the fleet: how often to
// read, and how wide the bus window is.
type Options struct {
	// ReadEvery is how often the fleet is read. Zero takes DefaultReadEvery.
	ReadEvery time.Duration
	// WindowMS is the coalescing window asked of the bus, in milliseconds.
	// Zero takes DefaultWindowMS.
	WindowMS int

	// HeardAt is when this module last heard from a printer, or false for one it has
	// never heard. It is consulted once, when a printer is first seen, so that a machine
	// already absent at startup keeps the age the store remembers rather than being
	// dated from the moment this process began.
	HeardAt func(deviceID string) (time.Time, bool)
}

// withDefaults fills in what a caller left unset.
func (o Options) withDefaults() Options {
	if o.ReadEvery <= 0 {
		o.ReadEvery = DefaultReadEvery
	}

	if o.WindowMS == 0 {
		o.WindowMS = DefaultWindowMS
	}

	return o
}

// Feed watches every printer the host answers for: it owns the bus
// subscription and the periodic fleet read, and folds both into one State per
// device.
//
// One method takes the readings, Snapshots, and it is safe to call from any
// goroutine at any time, including before Run and after it returns. Nothing here
// is presentation.
type Feed struct {
	devices Devices
	conn    busapi.Opener
	options Options
	now     func() time.Time

	mu     sync.Mutex
	states map[string]State

	// resync is armed by the window callback when the host says continuity is
	// gone, and drained by the goroutine that reads. It is buffered and written
	// without waiting, so the callback never blocks on a read.
	resync chan struct{}

	// problems carries what could not be failed on, for a caller that logs.
	problems chan error
}

// NewFeed prepares a Feed over the whole fleet. It makes no call: the first read
// happens when Run starts.
//
// conn is the module's session, which is what busapi.Subscribe opens a stream
// on, and devices is the fleet client the periodic read goes through. Both are
// required: a Feed that cannot read its fleet is not a Feed.
func NewFeed(conn busapi.Opener, devices Devices, options Options) (*Feed, error) {
	if conn == nil || devices == nil {
		return nil, ErrNoSession
	}

	return &Feed{
		devices:  devices,
		conn:     conn,
		options:  options.withDefaults(),
		now:      time.Now,
		states:   map[string]State{},
		resync:   make(chan struct{}, 1),
		problems: make(chan error, problemsBuffer),
	}, nil
}

// Run watches the fleet until ctx ends, and returns nil when it does.
//
// The first read happens before the subscription opens, so a snapshot taken in
// the first second of the module's life says what the printers are rather than
// nothing at all — and so a telemetry frame for a printer this feed has not been
// told about is not mistaken for one it knows. After that the reads run on their
// own goroutine and the stream is followed on this one, which is the separation
// that keeps a slow host answer off the window path. A read that fails does not
// end the watch, and a subscription the host ends is opened again a second
// later: neither is a reason to stop telling a caller what is known.
//
// Call it in its own goroutine, and take snapshots from anywhere.
func (f *Feed) Run(ctx context.Context) error {
	f.readAndReport(ctx)

	go f.poll(ctx)

	return f.follow(ctx)
}

// Snapshots reads every printer as it stands now, sorted by name and then id so
// a board is stable between readings.
func (f *Feed) Snapshots() []Snapshot {
	at := f.now()

	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]Snapshot, 0, len(f.states))

	for _, state := range f.states {
		out = append(out, state.Snapshot(at))
	}

	sort.Slice(out, func(i, j int) bool {
		left, right := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if left != right {
			return left < right
		}

		return out[i].ID < out[j].ID
	})

	return out
}

// Snapshot reads one printer as it stands now.
func (f *Feed) Snapshot(id string) (Snapshot, bool) {
	at := f.now()

	f.mu.Lock()
	defer f.mu.Unlock()

	state, ok := f.states[id]
	if !ok {
		return Snapshot{}, false
	}

	return state.Snapshot(at), true
}

// Count is how many printers this feed holds.
func (f *Feed) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.states)
}

// Problems is where a caller learns what this package refused to believe: a read
// that failed, a value this build could not read, a subscription that ended.
//
// The channel is buffered and written without waiting, so a caller that never
// reads it costs the stream nothing beyond a dropped problem. Nothing that
// arrives here changes a snapshot: a failed read leaves the last one standing
// and lets it age, which is a fact a caller can see for itself.
func (f *Feed) Problems() <-chan error { return f.problems }

// poll reads the fleet on the interval, and whenever the stream asked for a
// read. It runs on its own goroutine so that a read in flight is never a window
// waiting.
func (f *Feed) poll(ctx context.Context) {
	ticker := time.NewTicker(f.options.ReadEvery)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-f.resync:
		case <-ticker.C:
		}

		f.readAndReport(ctx)
	}
}

// follow opens the subscription and keeps opening it, until ctx ends.
//
// It names no origins, which means every origin this module may observe: the
// fleet is the subject, printers are added and retired without this process
// being told, and a subscription narrowed to the printers that existed at
// start-up would silently miss the one somebody plugged in at lunchtime.
func (f *Feed) follow(ctx context.Context) error {
	params := busapi.SubscribeParams{IntervalMS: f.options.WindowMS}

	for {
		err := busapi.Subscribe(ctx, f.conn, params, f.fold)

		if ctx.Err() != nil {
			return nil
		}

		f.report(err)

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(resubscribeDelay):
		}
	}
}

// fold applies one window, and it runs on the goroutine that reads the stream.
//
// It therefore does no I/O and makes no host call. A window callback that waited
// on a network call would stop this module reading the stream for as long as the
// call took: the host queues nothing for a slow reader without bound, so the
// windows behind it are lost and continuity goes with them, and every snapshot
// taken meanwhile would wait on the same lock. The read a resync calls for is
// asked for and made elsewhere.
//
// A frame about a printer this feed has not been told about is dropped: without
// a record there is no name and no connected flag, and a printer presented
// without those is worse than one not presented yet.
func (f *Feed) fold(window busapi.Window) error {
	if window.Resync {
		select {
		case f.resync <- struct{}{}:
		default:
		}
	}

	byDevice := Split(window.Telemetry)
	if len(byDevice) == 0 {
		return nil
	}

	at := f.now()

	f.mu.Lock()
	defer f.mu.Unlock()

	var problems []error

	for id, updates := range byDevice {
		state, known := f.states[id]
		if !known {
			continue
		}

		next, err := state.WithUpdates(updates, at)
		f.states[id] = next

		if err != nil {
			problems = append(problems, err)
		}
	}

	f.report(errors.Join(problems...))

	return nil
}

// read reads the fleet once and folds it in.
//
// A read that cannot complete every page changes nothing about which printers
// are held: deleting the fleet because page two timed out would erase every
// printer on the board for the length of an outage. Only a complete read is
// allowed to say a printer is gone.
func (f *Feed) read(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	devices, complete, err := f.list(ctx)
	if err != nil {
		return err
	}

	at := f.now()

	f.mu.Lock()
	defer f.mu.Unlock()

	present := make(map[string]bool, len(devices))
	problems := make([]error, 0, len(devices))

	for _, device := range devices {
		// List leaves a retired printer out, and a retired printer never comes
		// back — but Get still answers one, so a record that arrives retired is
		// not held at all.
		if device.Retired {
			continue
		}

		present[device.ID] = true

		state, known := f.states[device.ID]
		if !known && f.options.HeardAt != nil {
			if heard, ok := f.options.HeardAt(device.ID); ok {
				state = HeardSince(heard)
			}
		}

		next, applyErr := state.WithRecord(RecordFromDevice(device), at)
		f.states[device.ID] = next

		if applyErr != nil {
			problems = append(problems, applyErr)
		}
	}

	if complete {
		for id := range f.states {
			if !present[id] {
				delete(f.states, id)
			}
		}
	}

	return errors.Join(problems...)
}

// list reads every page of the fleet. It answers the devices it read and whether
// it reached the end.
func (f *Feed) list(ctx context.Context) ([]deviceapi.Device, bool, error) {
	var (
		devices  []deviceapi.Device
		offset   int
		expected = -1
	)

	for page := 0; page < maxPages; page++ {
		answer, err := f.devices.List(ctx, deviceapi.ListParams{Limit: deviceapi.MaxPageLimit, Offset: offset})
		if err != nil {
			return nil, false, fmt.Errorf("printer: read the fleet: %w", err)
		}

		devices = append(devices, answer.Items...)

		if expected < 0 {
			expected = answer.Total
		}

		offset += len(answer.Items)

		if len(answer.Items) == 0 || offset >= expected {
			return devices, true, nil
		}
	}

	// More printers than this module will hold. What was read is folded in and
	// nothing is forgotten, and the next read starts again from the first page.
	f.report(fmt.Errorf("printer: the fleet is longer than %d pages of %d", maxPages, deviceapi.MaxPageLimit))

	return devices, false, nil
}

// readAndReport reads once and reports what went wrong, unless it went wrong
// because the caller is shutting down.
func (f *Feed) readAndReport(ctx context.Context) {
	if err := f.read(ctx); err != nil && ctx.Err() == nil {
		f.report(err)
	}
}

// report offers one problem to a caller that may not be reading.
func (f *Feed) report(err error) {
	if err == nil {
		return
	}

	select {
	case f.problems <- err:
	default:
	}
}
