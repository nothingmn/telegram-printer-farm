package events

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/event"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// frame renders one CloudEvents envelope the way the host publishes it.
func frame(t *testing.T, kind, device string, data any) json.RawMessage {
	t.Helper()

	body, err := json.Marshal(map[string]any{
		"specversion": "1.0",
		"id":          "e-" + device + "-" + kind,
		"source":      "urn:prusa:site:home/device/" + device,
		"type":        event.CoreNamespace + "device." + kind,
		"time":        "2026-11-27T10:00:00Z",
		"evclass":     "state",
		"data":        data,
	})
	if err != nil {
		t.Fatalf("render the frame: %v", err)
	}

	return body
}

// TestASettledPrintCarriesHowItEnded reads the four outcomes out of the one frame
// that carries them, and `unknown` is its own outcome rather than a failure.
func TestASettledPrintCarriesHowItEnded(t *testing.T) {
	for _, outcome := range []string{"finished", "failed", "cancelled", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			held, ok := decode(frame(t, "job.settled", "abc", map[string]any{
				"job_id":              "j1",
				"path":                "usb/models/milk-crate.bgcode",
				"display_name":        "milk-crate",
				"outcome":             outcome,
				"progress":            63,
				"machine_state":       "FIN_OK",
				"filament_used_mm":    1234.5,
				"filament_used_known": true,
			}))
			if !ok {
				t.Fatal("the frame was not read")
			}

			if held.Kind != JobSettled {
				t.Fatalf("the frame reads as %q, want %q", held.Kind, JobSettled)
			}

			if string(held.Outcome) != outcome {
				t.Fatalf("the outcome reads %q, want %q", held.Outcome, outcome)
			}

			if held.DeviceID != "abc" {
				t.Fatalf("the device reads %q, want abc", held.DeviceID)
			}

			if held.File != "milk-crate" {
				t.Fatalf("the file reads %q, want milk-crate", held.File)
			}

			if !held.ProgressKnown || held.Progress != 63 {
				t.Fatalf("the progress reads %v/%v, want 63 and known", held.Progress, held.ProgressKnown)
			}

			if !held.FilamentKnown {
				t.Fatal("the filament reading was lost")
			}
		})
	}
}

// TestAnAwaitingOperatorIssueNeedsAPerson is the one issue that is an alert, and
// the one that only looks like one: `departed` means the session ended, which is a
// printer switched off overnight and not a fault.
func TestAnAwaitingOperatorIssueNeedsAPerson(t *testing.T) {
	waiting, ok := decode(frame(t, "issues.changed", "abc", map[string]any{
		"device_id": "abc",
		"issues": []map[string]string{
			{"reason": ReasonAwaitingOperator, "severity": "error", "detail": "Filament runout detected"},
		},
		"dialog": map[string]any{"id": 4, "title": "Filament runout detected", "buttons": []string{"Retry", "Cancel"}},
	}))
	if !ok {
		t.Fatal("the issues frame was not read")
	}

	if !waiting.NeedsPerson() {
		t.Fatal("awaiting_operator did not ask for a person")
	}

	departed, ok := decode(frame(t, "issues.changed", "abc", map[string]any{
		"device_id": "abc",
		"issues": []map[string]string{
			{"reason": ReasonDeparted, "severity": "warning"},
		},
	}))
	if !ok {
		t.Fatal("the departure frame was not read")
	}

	if departed.NeedsPerson() {
		t.Fatal("a departed printer asked for a person")
	}
}

// TestARecordChangeIsReadAndIsNotAJob reads the frame that says a printer left,
// which carries no job and must not be mistaken for one.
func TestARecordChangeIsReadAndIsNotAJob(t *testing.T) {
	held, ok := decode(frame(t, "record.changed", "abc", map[string]any{
		"device_id": "abc",
		"name":      "Hermes MK4",
		"connected": false,
		"changed":   []string{"connected"},
	}))
	if !ok {
		t.Fatal("the record frame was not read")
	}

	if held.Kind != RecordChanged || held.Connected || held.Name != "Hermes MK4" {
		t.Fatalf("the frame reads %+v", held)
	}

	if held.JobID != "" {
		t.Fatalf("a record change carries job %q", held.JobID)
	}
}

// TestAReplayedFrameIsSilent is the restart rule: a print this module has already
// told somebody about is recorded against its device and job id, so a resumed
// stream, a doubled window and a second process all fold into one message.
func TestAReplayedFrameIsSilent(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	if err := st.NoteAnnounced("abc", "j1", string(JobStarted)); err != nil {
		t.Fatalf("note the announced frame: %v", err)
	}

	var announced []Event

	watcher := NewWatcher(nil, st, func(held Event) { announced = append(announced, held) }, nil, Options{})

	window := busapi.Window{
		Events: []json.RawMessage{frame(t, "job.started", "abc", map[string]any{"job_id": "j1"})},
		Cursor: "c1",
	}

	if err := watcher.fold(window); err != nil {
		t.Fatalf("fold: %v", err)
	}

	if len(announced) != 0 {
		t.Fatalf("%d frames were announced twice", len(announced))
	}

	if got := st.Cursor(); got != "c1" {
		t.Fatalf("the cursor reads %q, want c1", got)
	}
}

// TestAFirstWindowIsAnnounced is the other half: a print this module has not said
// anything about is news.
func TestAFirstWindowIsAnnounced(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	var announced []Event

	watcher := NewWatcher(nil, st, func(held Event) { announced = append(announced, held) },
		nil, Options{Name: func(string) (string, bool) { return "Hermes MK4", true }})

	window := busapi.Window{
		Events: []json.RawMessage{frame(t, "job.started", "abc", map[string]any{"job_id": "j2"})},
		Cursor: "c2",
	}

	if err := watcher.fold(window); err != nil {
		t.Fatalf("fold: %v", err)
	}

	if len(announced) != 1 {
		t.Fatalf("%d frames were announced, want 1", len(announced))
	}

	if announced[0].Name != "Hermes MK4" {
		t.Fatalf("the frame names the printer %q", announced[0].Name)
	}

	if !st.WasAnnounced("abc", "j2", string(JobStarted)) {
		t.Fatal("the announced frame was not recorded, so a restart would announce it again")
	}
}

// TestALostCursorIsOneCatchUpAndNoMessages is the resync rule: continuity is gone,
// so the window is not news — one catch-up read covers the gap, and every frame in
// it is recorded as already said.
func TestALostCursorIsOneCatchUpAndNoMessages(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	var (
		announced int
		catchUps  int
	)

	watcher := NewWatcher(nil, st,
		func(Event) { announced++ },
		func(context.Context, time.Time, time.Time) { catchUps++ },
		Options{})

	window := busapi.Window{
		Resync: true,
		Events: []json.RawMessage{
			frame(t, "job.settled", "abc", map[string]any{"job_id": "j3", "outcome": "finished"}),
			frame(t, "job.started", "abc", map[string]any{"job_id": "j4"}),
		},
		Cursor: "c3",
	}

	if err := watcher.fold(window); err != nil {
		t.Fatalf("fold: %v", err)
	}

	if catchUps != 1 {
		t.Fatalf("%d catch-up reads ran, want 1", catchUps)
	}

	if announced != 0 {
		t.Fatalf("%d old prints were announced as news", announced)
	}

	if !st.WasAnnounced("abc", "j3", string(JobSettled)) {
		t.Fatal("a frame from a resynced window would be announced on the next resume")
	}
}

// TestAFrameFromAnotherOriginIsIgnored keeps a fan-out window honest: the
// subscription names every origin the module may observe, and a frame whose source
// is not a device says nothing about any printer.
func TestAFrameFromAnotherOriginIsIgnored(t *testing.T) {
	body, err := json.Marshal(map[string]any{
		"specversion": "1.0",
		"id":          "e1",
		"source":      "urn:prusa:site:home/server/abc",
		"type":        event.TypeDeviceJobStarted,
		"time":        "2026-11-27T10:00:00Z",
		"evclass":     "state",
		"data":        map[string]any{"job_id": "j1"},
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	if _, ok := decode(body); ok {
		t.Fatal("a frame from a server origin was read as a printer's")
	}
}

// TestTheTypesAreThePlatformsOwn holds the filter to the SDK's constants: a
// subscription naming a type by hand is one that drifts when the platform renames
// one.
func TestTheTypesAreThePlatformsOwn(t *testing.T) {
	want := map[string]bool{
		event.TypeDeviceJobStarted:    true,
		event.TypeDeviceJobSettled:    true,
		event.TypeDeviceIssuesChanged: true,
		event.TypeDeviceRecordChanged: true,
	}

	for _, held := range Types {
		if !want[held] {
			t.Fatalf("the subscription asks for %q, which is not one of the four", held)
		}

		delete(want, held)
	}

	for missing := range want {
		t.Fatalf("the subscription does not ask for %q", missing)
	}
}
