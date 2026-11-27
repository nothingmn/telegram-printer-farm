// Package printer tracks every printer a Prusa Connect instance knows and says
// what is known about each together with how old that knowledge is.
//
// It holds no presentation and no policy. It does not decide what a bot says
// about a paused print, how often anything is announced, or whether a message
// is sent at all. It answers three questions per printer: what it last
// reported, when that last changed, and whether the answer still describes the
// printer.
//
// The reducer — Apply, State, Snapshot, the path readers and the offline rule —
// is the one written for wled-printer-status, where it has been driven by a real
// printer since 2026-11-18. This package keeps it and replaces that module's
// one-printer Source with a Feed over the whole fleet: one subscription for
// every device the module may observe, demultiplexed by device id, and one
// device.list read that both reconciles the fleet and snapshots each printer.
//
// # The two views a host offers, and why neither expires
//
// A module reads printers two ways. deviceapi.Client.List answers the record the
// host holds — a typed Device carrying Connected, Issues, Dialog and the
// addressable state tree under State map[string]json.RawMessage, keyed by path.
// busapi.Subscribe answers a stream of windows, each carrying the newest value
// of every path that moved since the window before and nothing at all for a path
// that did not move.
//
// So the stream is a patch stream and the record is a snapshot, and the host
// expires neither:
//
//   - Device.State is documented as "the addressable state tree the device last
//     reported" (sdk/deviceapi/wire.go). A printer that went away keeps the tree
//     it had, and nothing in the host dates it.
//   - /state carries ten values — IDLE, BUSY, READY, PRINTING, PAUSED, FINISHED,
//     STOPPED, ATTENTION, ERROR, UNKNOWN — and OFFLINE is not among them.
//     Nothing in the tree means "gone".
//   - Device.Connected is the only field that says gone, and it is the host's
//     answer about a session rather than the printer's word.
//
// Put together, a caller that reads the tree and nothing else will say
// "PRINTING, 94%, six minutes left" about a printer that was switched off at
// 14:02 and has not been heard from since. That sentence is why this package
// exists.
//
// # The offline rule
//
// When Connected is false the snapshot reports not-connected, and no reading in
// it is presented as describing the printer now:
//
//   - Snapshot.Connected is false, from the host's own record.
//   - Job.Live is false, so every number in Job is a memory.
//   - LiveProgress and LiveRemaining answer ok=false, which is the pair a caller
//     should render from: there is no way to reach a progress figure through them
//     that is not a present-tense reading.
//   - The last readings are still there, because they are facts. "Last reported
//     94% at 14:02" is what Snapshot.Job.Progress.Value and Snapshot.LastChange
//     say between them, and Snapshot.Age says how long ago that was.
//
// The same bar applies to a printer that is connected but has gone quiet: a
// reading older than StaleAfter sets Stale and clears Job.Live, so a tree the
// module has not heard a change in for half a minute is not shown as a live job.
//
// # A fleet, and what that costs
//
// A printer that has just been admitted has no record in this package until the
// next list read, and its telemetry arriving before then is dropped: this
// package will not present a printer it has not been told the name and the
// connected flag of. A printer that leaves the list — retired, or removed — is
// forgotten entirely, which is the one case where a name disappears from the
// board rather than ageing.
//
// # What is not here
//
// No Telegram client, no message, no transition and no schedule: internal/fleet
// derives transitions from these snapshots, and internal/bot decides what
// anything says. Nothing in this package has run against a live host from this
// module — there is no bus until a module is installed and serving — so the
// subscription and the read are exercised against fakes only.
package printer
