package bot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Pause and Resume act on one tap. They are reversible — one tap takes the other
// verb back — so neither asks for a confirmation, and both are refused unless the
// guard accepts them in the state the printer is in *now*, read from the record
// rather than from the state that drew the button.
func (c *Chat) Pause(code string) error { return c.act(code, VerbPause) }

// Resume is the other half of Pause.
func (c *Chat) Resume(code string) error { return c.act(code, VerbResume) }

// The bounded wait after a verb the host accepted.
//
// A printer does not acknowledge a pause in the same breath as it receives one:
// it finishes what it is doing, writes the state and publishes it, and a module
// that read the record once and drew it would show PRINTING and [Pause] for a
// pause that had already been accepted — the operator's own defect, measured on
// the live bot. So the record is read again a few times, a third of a second
// apart, until the state word actually differs, and the card is drawn from that
// read. The whole wait is under a second: the host gives a call into this module
// ten, and a queue that slept longer would hold every other chat's message.
const (
	// verbConfirmAttempts is how many times the record is read after the verb.
	verbConfirmAttempts = 4

	// verbConfirmGap is the wait between two of those reads.
	verbConfirmGap = 300 * time.Millisecond
)

// act sends one reversible verb and repaints the card with what happened.
//
// The read, the command and the repaint all run on the send queue's goroutine:
// a handler that waited on a printer would hold up the next update, and the host
// gives a call into this module ten seconds.
func (c *Chat) act(code, verb string) error {
	return c.Paint(func(ctx context.Context) (Page, error) {
		snapshot, known := Resolve(code, c.Farm.Snapshots())
		if !known {
			return gonePage(c.FarmName), nil
		}

		device, err := c.Farm.Record(ctx, snapshot.ID)
		if err != nil {
			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"The printer's record could not be read, so nothing was sent: "+err.Error()), nil
		}

		// A button from a message drawn while the module held the grant is still
		// pressable after an administrator took it back, so the grant is asked
		// again rather than assumed from the keyboard.
		if controls := c.permission(ctx, snapshot.ID); !controls.Offers() {
			c.Logf("a %s for printer %s was not sent: this module may not operate it",
				shortVerb(verb), snapshot.ID)

			return cardWithNote(snapshot, device, c.Guard, controls,
				"Nothing was sent: this bot may read this printer and not control it."), nil
		}

		state := stateOf(device)

		if !c.Guard.AcceptsVerb(device.Capabilities, device.Driver, state, verb) {
			reason := c.Guard.Why(device.Driver, state, device.Capabilities, verb)
			c.Logf("a %s was not offered: printer %s: %s", shortVerb(verb), snapshot.ID, reason)

			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"Nothing was sent: "+reason), nil
		}

		result, err := c.Farm.Command(ctx, snapshot.ID, verb)
		switch {
		case err != nil:
			c.Logf("the %s for printer %s did not reach it: %v", shortVerb(verb), snapshot.ID, err)

			if isDenied(err) {
				return c.denied(ctx, snapshot, device, verb)
			}

			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"That did not reach the printer: "+err.Error()), nil
		case !result.OK:
			reason := result.MachineReason
			if reason == "" {
				reason = "the printer gave no reason"
			}

			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"The printer refused it: "+reason), nil
		}

		c.Logf("%s was sent to printer %s", shortVerb(verb), snapshot.ID)

		// The state the card is drawn against moves because of this, and it moves
		// a moment later — so it is read again until it has, rather than once and
		// assumed.
		after, confirmed := c.awaitState(ctx, snapshot.ID, state)

		note := verbWord(verb) + " sent."
		if !confirmed {
			c.Logf("the %s for printer %s was accepted and printer %s still reports %q",
				shortVerb(verb), snapshot.ID, snapshot.ID, state)

			note = verbWord(verb) + " was sent, but the printer has not confirmed it yet."
		}

		return cardWithNote(snapshot, after, c.Guard, c.permission(ctx, snapshot.ID), note), nil
	})
}

// awaitState re-reads a printer's record until its state word differs from the one
// a verb was sent in, and answers the freshest record it read and whether it saw
// the change.
//
// The wait is bounded: at most verbConfirmAttempts reads, verbConfirmGap apart. A
// printer that never moves on is painted as it was, with a sentence that says so —
// the verb was accepted by the host and that is not the same thing as a state that
// changed, and a card that claimed otherwise would be inventing a fact.
func (c *Chat) awaitState(ctx context.Context, deviceID, from string) (deviceapi.Device, bool) {
	held, err := c.Farm.Record(ctx, deviceID)
	if err != nil {
		return held, false
	}

	for attempt := 1; attempt < verbConfirmAttempts; attempt++ {
		if !sleep(ctx, verbConfirmGap) {
			return held, false
		}

		after, err := c.Farm.Record(ctx, deviceID)
		if err != nil {
			continue
		}

		held = after

		if stateOf(after) != from {
			return after, true
		}
	}

	return held, false
}

// denied is the answer to a verb the host refused for want of the operate class:
// the remembered answer was wrong, so it is dropped and the card is drawn from a
// fresh one — which now says what an administrator has to do about it.
func (c *Chat) denied(ctx context.Context, snapshot printer.Snapshot, device deviceapi.Device, verb string) (Page, error) {
	if c.Control != nil {
		c.Control.Denied(snapshot.ID)
	}

	c.Logf("a %s for printer %s was refused for want of the operate class; the permission is "+
		"asked about again", shortVerb(verb), snapshot.ID)

	return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
		"The server refused it: this bot may read this printer and not control it."), nil
}

// isDenied reports the host's refusal of a call for want of a class on a device.
//
// It is a match on the fault code in the message because that is what the wire
// carries: the session answers a coded fault, and `core.auth/ACCESS_DENIED` is the
// only thing about it this bot acts on.
func isDenied(err error) bool {
	return err != nil && strings.Contains(err.Error(), "ACCESS_DENIED")
}

// AskStop draws the confirmation, and sends nothing.
//
// It mints the nonce the confirm button carries and keeps it in the store with a
// sixty-second window, together with the print the printer is running at this
// moment. A Stop button from a chat's history is pressable a week later, when that
// print is long gone, and the nonce is what makes such a press refused rather
// than a stop of the next job.
func (c *Chat) AskStop(code string) error {
	return c.Paint(func(ctx context.Context) (Page, error) {
		snapshot, known := Resolve(code, c.Farm.Snapshots())
		if !known {
			return gonePage(c.FarmName), nil
		}

		device, err := c.Farm.Record(ctx, snapshot.ID)
		if err != nil {
			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"The printer's record could not be read, so nothing can be confirmed: "+err.Error()), nil
		}

		if controls := c.permission(ctx, snapshot.ID); !controls.Offers() {
			c.Logf("a stop for printer %s was not offered: this module may not operate it", snapshot.ID)

			return cardWithNote(snapshot, device, c.Guard, controls,
				"There is nothing to confirm: this bot may read this printer and not control it."), nil
		}

		state := stateOf(device)

		if !c.Guard.AcceptsVerb(device.Capabilities, device.Driver, state, VerbStop) {
			reason := c.Guard.Why(device.Driver, state, device.Capabilities, VerbStop)
			c.Logf("a stop was not offered: printer %s: %s", snapshot.ID, reason)

			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"There is nothing to stop: "+reason), nil
		}

		jobs, err := c.Farm.Jobs(ctx, snapshot.ID)
		if err != nil {
			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"The print on the printer could not be read, so a stop cannot be confirmed: "+err.Error()), nil
		}

		confirmation := store.Confirmation{
			ChatID:   c.ChatID,
			UserID:   c.User.ID,
			DeviceID: snapshot.ID,
			JobID:    currentJob(jobs),
			Verb:     VerbStop,
		}

		var nonce string

		err = c.Update(func(doc *store.Document) error {
			var inner error

			nonce, inner = doc.AddConfirmation(confirmation, c.Now.UTC())

			return inner
		})
		if err != nil {
			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"A confirmation could not be prepared, so nothing can be stopped: "+err.Error()), nil
		}

		return StopPage(snapshot, device, nonce), nil
	})
}

// ConfirmStop is the press on [Stop it]: every check the nonce exists for, and
// then the verb.
//
// The order is the whole of the safety here. The nonce must be one this module
// holds, unexpired, minted for this chat, and minted for the print the printer is
// running *now* — and the verb is re-checked against live state immediately
// before it is sent, never against the state that drew the button. Anything that
// fails is logged with which check failed and the confirmation is dropped, so a
// second press cannot succeed where the first was refused.
func (c *Chat) ConfirmStop(nonce string) error {
	return c.Paint(func(ctx context.Context) (Page, error) {
		doc := c.Doc()

		confirmation, known := doc.ConfirmationByNonce(nonce)
		if !known {
			c.Logf("a stop confirmation with an unknown nonce was refused: chat %d, user %d, nonce %q",
				c.ChatID, c.User.ID, nonce)

			return c.staleStop(ctx, "That confirmation is no longer one this bot stands behind. Nothing was sent.")
		}

		switch {
		case confirmation.ChatID != c.ChatID:
			c.Logf("a stop confirmation was refused because it was minted for chat %d and pressed in %d",
				confirmation.ChatID, c.ChatID)
			c.ForgetNonce(nonce)

			return c.staleStop(ctx, "That confirmation belongs to another chat. Nothing was sent.")
		case confirmation.Expired(c.Now.UTC()):
			c.Logf("a stop confirmation was refused because it expired %s ago",
				c.Now.Sub(confirmation.IssuedAt.Add(store.ConfirmationTTL)).Round(1e9))
			c.ForgetNonce(nonce)

			return c.staleStop(ctx, "That confirmation expired. Nothing was sent; ask again if you still mean it.")
		case confirmation.Verb != VerbStop:
			c.Logf("a confirmation nonce minted for %q was pressed as a stop", confirmation.Verb)
			c.ForgetNonce(nonce)

			return c.staleStop(ctx, "That button was not for stopping. Nothing was sent.")
		}

		snapshot, seen := find(confirmation.DeviceID, c.Farm.Snapshots())
		if !seen {
			c.ForgetNonce(nonce)

			return gonePage(c.FarmName), nil
		}

		device, err := c.Farm.Record(ctx, snapshot.ID)
		if err != nil {
			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"The printer's record could not be read, so nothing was sent: "+err.Error()), nil
		}

		if controls := c.permission(ctx, snapshot.ID); !controls.Offers() {
			c.Logf("a confirmed stop for printer %s was refused: this module may not operate it", snapshot.ID)
			c.ForgetNonce(nonce)

			return cardWithNote(snapshot, device, c.Guard, controls,
				"Nothing was sent: this bot may read this printer and not control it."), nil
		}

		state := stateOf(device)

		if !c.Guard.AcceptsVerb(device.Capabilities, device.Driver, state, VerbStop) {
			reason := c.Guard.Why(device.Driver, state, device.Capabilities, VerbStop)
			c.Logf("a confirmed stop was refused: printer %s: %s", snapshot.ID, reason)
			c.ForgetNonce(nonce)

			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"Nothing was sent: "+reason), nil
		}

		jobs, err := c.Farm.Jobs(ctx, snapshot.ID)
		if err != nil {
			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"The print on the printer could not be read, so nothing was sent: "+err.Error()), nil
		}

		if now := currentJob(jobs); now != confirmation.JobID {
			c.Logf("a stop confirmation was refused because it was minted for job %q and the printer is running %q",
				confirmation.JobID, now)
			c.ForgetNonce(nonce)

			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"The printer is not running the print that confirmation was for. Nothing was sent."), nil
		}

		result, err := c.Farm.Command(ctx, snapshot.ID, VerbStop)
		c.ForgetNonce(nonce)

		switch {
		case err != nil:
			c.Logf("the stop for printer %s did not reach it: %v", snapshot.ID, err)

			if isDenied(err) {
				return c.denied(ctx, snapshot, device, VerbStop)
			}

			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"That did not reach the printer: "+err.Error()), nil
		case !result.OK:
			reason := result.MachineReason
			if reason == "" {
				reason = "the printer gave no reason"
			}

			return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID),
				"The printer refused it: "+reason), nil
		}

		c.Logf("a print on printer %s was stopped from chat %d by user %d", snapshot.ID, c.ChatID, c.User.ID)

		// The print is stopped the moment the host takes the verb; what moves a
		// moment later is the state word, and the card is drawn from the state it
		// has reached rather than the one it was stopped from.
		after, confirmed := c.awaitState(ctx, snapshot.ID, state)

		note := "Stop sent: the print on the bed is lost."
		if !confirmed {
			c.Logf("the stop for printer %s was accepted and printer %s still reports %q",
				snapshot.ID, snapshot.ID, state)

			note = "Stop was sent, but the printer has not confirmed it yet: the print on the bed is lost."
		}

		return cardWithNote(snapshot, after, c.Guard, c.permission(ctx, snapshot.ID), note), nil
	})
}

// staleStop paints the card again with the sentence about a refused
// confirmation, and falls back to a plain page when the printer cannot be read.
func (c *Chat) staleStop(ctx context.Context, note string) (Page, error) {
	if c.Board == nil {
		return Page{Screen: store.ScreenFleet, Text: note}, nil
	}

	held, known := c.Board.View(c.ChatID)
	if !known || held.Device == "" {
		return Page{Screen: store.ScreenFleet, Text: note, Keys: keyboard([]telegram.InlineKeyboardButton{back("fl", "")})}, nil
	}

	snapshot, seen := find(held.Device, c.Farm.Snapshots())
	if !seen {
		return gonePage(c.FarmName), nil
	}

	device, err := c.Farm.Record(ctx, snapshot.ID)
	if err != nil {
		return Page{Screen: store.ScreenFleet, Text: note, Keys: keyboard([]telegram.InlineKeyboardButton{back("fl", "")})}, nil
	}

	return cardWithNote(snapshot, device, c.Guard, c.permission(ctx, snapshot.ID), note), nil
}

// ForgetNonce drops one confirmation, used or refused.
func (c *Chat) ForgetNonce(nonce string) {
	err := c.Update(func(doc *store.Document) error {
		doc.DropConfirmation(nonce)

		return nil
	})
	if err != nil {
		c.Logf("a used confirmation could not be dropped: %v", err)
	}
}

// cardWithNote is the card with one sentence above it: what was sent, or why
// nothing was. It is the answer to a press, and it is an edit of the message the
// press was on.
func cardWithNote(snapshot printer.Snapshot, device deviceapi.Device, guard *Guard, controls Controls, note string) Page {
	page := CardPage(snapshot, device, guard, controls)

	if note != "" {
		page.Text = note + "\n\n" + page.Text
	}

	return page
}

// gonePage is what a button for a printer that has left the farm answers with.
func gonePage(farmName string) Page {
	return Page{
		Screen: store.ScreenFleet,
		Text: farmName + " — that printer is not one I can see any more.\n\n" +
			"Nothing was sent. The fleet below is what this module may see now.",
		Keys: keyboard([]telegram.InlineKeyboardButton{btn("‹ Fleet", "fl")}),
	}
}

// currentJob is the id of the print on the bed, and empty when the printer is
// not printing one.
func currentJob(jobs deviceapi.Jobs) string {
	if jobs.Current == nil {
		return ""
	}

	return jobs.Current.ID
}

// verbWord is a verb as a sentence starts with it.
func verbWord(verb string) string {
	switch verb {
	case VerbPause:
		return "Pause"
	case VerbResume:
		return "Resume"
	case VerbStop:
		return "Stop"
	}

	return fmt.Sprintf("%q", verb)
}
