package bot

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
)

// The question this package asks the host about itself.
//
// A verb on a printer costs the operate class, and installing a module hands it
// the viewer role on the organization and nothing above it — so the install
// records `operate` and withholds it, saying "not granted operate" in a line that
// is easy to skim past. Every verb then answers
// `core.auth/ACCESS_DENIED: the caller reads this printer and does not hold the
// class this operation takes`. The grant that fixes it is one per device, written
// by a signed-in administrator; a module cannot write it for itself and no button
// on any screen can.
//
// So the module asks access.check before it offers a button rather than learning
// it from a refusal. With no subject in the question the host decides about the
// caller — this module — and a subject named in the body is refused with "this
// operation decides about the caller and about nobody else". That is the whole
// reason the check is worth making: it is the one answer about this module's own
// reach, and it costs one call per printer per minute.
const (
	// DeviceOperate is the class a capability verb takes.
	DeviceOperate = "operate"

	// DeviceObject is the object type a printer is asked about as.
	DeviceObject = "device"

	// ControlTTL is how long one answer about one printer is kept. A minute is
	// short enough that a grant an administrator writes appears without a restart
	// and long enough that a card redrawn every couple of seconds asks nothing.
	ControlTTL = 60 * time.Second
)

// Access is the host's access.check as this package asks it. accessapi.Client
// satisfies it; a module asks with no Subject, which is the only question about
// its own reach the host answers.
type Access interface {
	Check(ctx context.Context, params accessapi.CheckParams) (accessapi.Decision, error)
}

// Controls is what this module knows about its own permission to act on one
// printer, in the shape a screen needs it.
//
// The zero value is "nobody asked": an install with no host to ask, a test with no
// fake, a module whose bot half was built without one. It offers what the guard
// accepts, which is what this build did before the question existed.
type Controls struct {
	// Asked reports that the host was asked about this printer and answered.
	Asked bool
	// May reports that the host said this module may operate it.
	May bool
	// Subject is this module's own principal, `sink:` and its instance name.
	Subject string
}

// Offers reports whether a card may offer Pause, Resume and Stop: the host said
// yes, or nobody asked.
func (c Controls) Offers() bool { return !c.Asked || c.May }

// refusal is the one sentence a card says when the verbs are withheld: what is
// missing and who can fix it, in that order.
func (c Controls) refusal() string {
	return "An administrator must grant control on this printer: this bot may read it and not " +
		"control it, because installing a module grants reading only."
}

// request is the exact call that makes the sentence above stop being true, with
// both halves already filled in: the printer by the id this module reads from the
// fleet, and this module by its own principal.
//
// It is complete because a reader must never have to go looking. The device id is
// an opaque string the module happens to hold and a person does not, so a card that
// said "grant control on this printer" and left it at that would be a puzzle with
// the answer in somebody else's database. It is text rather than a button for a
// reason too: a module's own routes act as the module, and an act that grants
// access also takes a sign-in, so nothing this bot can draw could do it.
//
// A card that cannot name one of the halves says so, rather than printing
// something shaped like an id that nobody typed into a grant.
func (c Controls) request(deviceID string) string {
	deviceID = strings.TrimSpace(deviceID)
	subject := strings.TrimSpace(c.Subject)

	switch {
	case deviceID == "":
		return "This card cannot spell the request out: where this printer's id should be, nothing " +
			"could be read, and a grant names the id."
	case subject == "":
		return "This card cannot spell the request out: it does not know this module's own principal, " +
			"which is half of the grant."
	}

	return fmt.Sprintf("POST /api/v1/grants/%s/%s\n{\"relation\": \"operator\", \"subject\": \"%s\"}",
		DeviceObject, deviceID, subject)
}

// Control asks the host, per printer, whether this module may operate it, and
// remembers the answer for a short while.
//
// It is a cache and not a decision: nothing here grants anything, and an answer
// the host gave is not a guarantee — the host checks again when the verb is sent.
// What it buys is a button that is not offered where it cannot work.
type Control struct {
	access  Access
	subject string
	ttl     time.Duration
	now     func() time.Time
	logf    func(format string, args ...any)

	mu       sync.Mutex
	held     map[string]answer
	grumbled map[string]string
}

// answer is one printer's cached answer and when it was given.
type answer struct {
	may bool
	at  time.Time
}

// NewControl builds the check over one host client. subject is this module's own
// principal, `sink:` and the instance's name, and it is what a screen tells a
// reader to write a grant for.
func NewControl(access Access, subject string, logf func(format string, args ...any)) *Control {
	if logf == nil {
		logf = func(string, ...any) {}
	}

	return &Control{
		access:   access,
		subject:  subject,
		ttl:      ControlTTL,
		now:      time.Now,
		logf:     logf,
		held:     map[string]answer{},
		grumbled: map[string]string{},
	}
}

// Subject is this module's own principal.
func (c *Control) Subject() string {
	if c == nil {
		return ""
	}

	return c.subject
}

// Of answers whether this module may operate one printer.
//
// An answer the host could not give is not a no: the question is left unanswered,
// the previous answer stands if there is one, and the screen offers what the guard
// accepts rather than hiding a working button because somebody else's server
// hiccuped. A no is a fact about the grant, and only a no withholds anything.
func (c *Control) Of(ctx context.Context, deviceID string) Controls {
	if c == nil || c.access == nil || deviceID == "" {
		return Controls{}
	}

	now := c.now()

	c.mu.Lock()
	held, asked := c.held[deviceID]
	c.mu.Unlock()

	if asked && now.Sub(held.at) < c.ttl {
		return Controls{Asked: true, May: held.may, Subject: c.subject}
	}

	decision, err := c.access.Check(ctx, accessapi.CheckParams{
		Action:     DeviceOperate,
		ObjectType: DeviceObject,
		ObjectID:   deviceID,
	})
	if err != nil {
		c.grumble(deviceID, err)

		if asked {
			return Controls{Asked: true, May: held.may, Subject: c.subject}
		}

		return Controls{Subject: c.subject}
	}

	c.mu.Lock()
	changed := !asked || held.may != decision.Allowed
	c.held[deviceID] = answer{may: decision.Allowed, at: now}
	delete(c.grumbled, deviceID)
	c.mu.Unlock()

	if changed {
		c.report(deviceID, decision.Allowed)
	}

	return Controls{Asked: true, May: decision.Allowed, Subject: c.subject}
}

// Denied is what a verb's ACCESS_DENIED teaches: whatever was remembered was
// wrong, so the next screen asks again instead of trusting it for another minute.
//
// It drops the answer rather than recording a no, because the point of asking is
// to read the grant — and a grant an administrator has just written is exactly the
// case a remembered no would hold back for a minute.
func (c *Control) Denied(deviceID string) {
	if c == nil || deviceID == "" {
		return
	}

	c.mu.Lock()
	delete(c.held, deviceID)
	c.mu.Unlock()
}

// report writes one line when a printer's controllability changes, and nothing on
// a check that found what it already held.
func (c *Control) report(deviceID string, may bool) {
	if may {
		c.logf("printer %s: this module may operate it; its card offers the verbs", deviceID)

		return
	}

	c.logf("printer %s: this module may read it and not operate it; an administrator must grant "+
		"control on it (POST /api/v1/grants/%s/%s with relation operator for %s)",
		deviceID, DeviceObject, deviceID, c.subject)
}

// grumble says once per new reason that the question could not be answered. A host
// that refuses the question is not an answer about the printer, and repeating it
// on every card would be one line per repaint.
func (c *Control) grumble(deviceID string, err error) {
	text := err.Error()

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.grumbled[deviceID] == text {
		return
	}

	c.grumbled[deviceID] = text

	c.logf("printer %s: whether this module may operate it could not be asked: %v", deviceID, err)
}
