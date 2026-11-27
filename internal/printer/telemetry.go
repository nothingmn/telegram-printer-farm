package printer

import (
	"encoding/json"
	"strings"

	"github.com/prusa3d/prusa-connect/sdk/event"
)

// sample is the part of one telemetry frame this package reads.
//
// A frame in a window is the CloudEvents envelope the host published, whole: its
// source is the origin of the device that reported and its data is the path and
// the value, {"path":"/job/progress","value":94}. The envelope carries the class,
// the sequence and the site beside them, none of which a reader of one printer
// needs.
type sample struct {
	Source string `json:"source"`
	Data   struct {
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	} `json:"data"`
}

// splitFrame is the part of one telemetry frame a reader needs: the source it
// came from and the one path it carries. It is the one decoder both Updates and
// Split read a window through, so a change to the envelope is one change.
func splitFrame(frame json.RawMessage) (sample, bool) {
	var decoded sample

	if err := json.Unmarshal(frame, &decoded); err != nil {
		return sample{}, false
	}

	return decoded, true
}

// Split reads one window's telemetry and returns each device's patches, keyed by
// device id, in the order the window carried them.
//
// It is what a fleet reader applies: the subscription names no origins, so a
// window carries every device this module may observe, and the frames have to be
// handed to the printer they are about. A frame this build cannot read, one whose
// path is not an address in the tree, and one from an origin that is not a device
// are all silence rather than failure: a window is a fan-out of everything the
// subscriber may see, and one unreadable frame in it says nothing about any
// printer.
func Split(frames []json.RawMessage) map[string][]Update {
	var out map[string][]Update

	for _, frame := range frames {
		decoded, ok := splitFrame(frame)
		if !ok {
			continue
		}

		id, ok := deviceOf(decoded.Source)
		if !ok {
			continue
		}

		if decoded.Data.Path == "" || decoded.Data.Path[0] != '/' || decoded.Data.Value == nil {
			continue
		}

		if out == nil {
			out = make(map[string][]Update, 1)
		}

		out[id] = append(out[id], Update{Path: decoded.Data.Path, Value: decoded.Data.Value})
	}

	return out
}

// Updates reads one window's telemetry and returns the patches that are about
// deviceID, in the order the window carried them.
//
// Frames about another device are dropped, as is a frame this build cannot read
// and one whose path is not an address in the tree. Both are silence rather than
// failure: a window is a fan-out of everything the subscriber may see, and one
// unreadable frame in it says nothing about the printer a caller tracks.
//
// The window's telemetry lane is what to pass. It is the newest value of each path
// that moved during the window and never a whole tree, so the result is a patch
// list: apply it to what you hold, do not replace what you hold with it.
func Updates(frames []json.RawMessage, deviceID string) []Update {
	return Split(frames)[deviceID]
}

// DeviceOf reads the device id out of a source URN, whose form is
// "urn:prusa:site:<site>/<kind>/<id>" (sdk/event.SourceURN). A source that is not
// a device origin, or has nothing after its last slash, is not one this package
// reads.
//
// It is exported because the durable events internal/events follows arrive on
// the same URN, and one reader of the form is better than two.
func DeviceOf(source string) (string, bool) { return deviceOf(source) }

// deviceOf reads the device id out of a source URN, whose form is
// "urn:prusa:site:<site>/<kind>/<id>" (sdk/event.SourceURN). A source that is not
// a device origin, or has nothing after its last slash, is not one this package
// reads.
func deviceOf(source string) (string, bool) {
	slash := strings.LastIndexByte(source, '/')
	if slash < 0 || slash == len(source)-1 {
		return "", false
	}

	id := source[slash+1:]
	before := source[:slash]

	kindSlash := strings.LastIndexByte(before, '/')
	if kindSlash < 0 || before[kindSlash+1:] != event.KindDevice.String() {
		return "", false
	}

	return id, true
}
