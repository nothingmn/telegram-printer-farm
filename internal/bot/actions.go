package bot

import (
	"context"
	"fmt"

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
			return cardWithNote(snapshot, device, c.Guard,
				"The printer's record could not be read, so nothing was sent: "+err.Error()), nil
		}

		state := stateOf(device)

		if !c.Guard.AcceptsVerb(device.Capabilities, device.Driver, state, verb) {
			reason := c.Guard.Why(device.Driver, state, device.Capabilities, verb)
			c.Logf("a %s was not offered: printer %s: %s", shortVerb(verb), snapshot.ID, reason)

			return cardWithNote(snapshot, device, c.Guard, "Nothing was sent: "+reason), nil
		}

		result, err := c.Farm.Command(ctx, snapshot.ID, verb)
		switch {
		case err != nil:
			c.Logf("the %s for printer %s did not reach it: %v", shortVerb(verb), snapshot.ID, err)

			return cardWithNote(snapshot, device, c.Guard,
				"That did not reach the printer: "+err.Error()), nil
		case !result.OK:
			reason := result.MachineReason
			if reason == "" {
				reason = "the printer gave no reason"
			}

			return cardWithNote(snapshot, device, c.Guard, "The printer refused it: "+reason), nil
		}

		c.Logf("%s was sent to printer %s", shortVerb(verb), snapshot.ID)

		// The state the card is drawn against moves because of this, so it is
		// read again rather than assumed.
		after, err := c.Farm.Record(ctx, snapshot.ID)
		if err != nil {
			after = device
		}

		return cardWithNote(snapshot, after, c.Guard, verbWord(verb)+" sent."), nil
	})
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
			return cardWithNote(snapshot, device, c.Guard,
				"The printer's record could not be read, so nothing can be confirmed: "+err.Error()), nil
		}

		state := stateOf(device)

		if !c.Guard.AcceptsVerb(device.Capabilities, device.Driver, state, VerbStop) {
			reason := c.Guard.Why(device.Driver, state, device.Capabilities, VerbStop)
			c.Logf("a stop was not offered: printer %s: %s", snapshot.ID, reason)

			return cardWithNote(snapshot, device, c.Guard, "There is nothing to stop: "+reason), nil
		}

		jobs, err := c.Farm.Jobs(ctx, snapshot.ID)
		if err != nil {
			return cardWithNote(snapshot, device, c.Guard,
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
			return cardWithNote(snapshot, device, c.Guard,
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
			return cardWithNote(snapshot, device, c.Guard,
				"The printer's record could not be read, so nothing was sent: "+err.Error()), nil
		}

		state := stateOf(device)

		if !c.Guard.AcceptsVerb(device.Capabilities, device.Driver, state, VerbStop) {
			reason := c.Guard.Why(device.Driver, state, device.Capabilities, VerbStop)
			c.Logf("a confirmed stop was refused: printer %s: %s", snapshot.ID, reason)
			c.ForgetNonce(nonce)

			return cardWithNote(snapshot, device, c.Guard, "Nothing was sent: "+reason), nil
		}

		jobs, err := c.Farm.Jobs(ctx, snapshot.ID)
		if err != nil {
			return cardWithNote(snapshot, device, c.Guard,
				"The print on the printer could not be read, so nothing was sent: "+err.Error()), nil
		}

		if now := currentJob(jobs); now != confirmation.JobID {
			c.Logf("a stop confirmation was refused because it was minted for job %q and the printer is running %q",
				confirmation.JobID, now)
			c.ForgetNonce(nonce)

			return cardWithNote(snapshot, device, c.Guard,
				"The printer is not running the print that confirmation was for. Nothing was sent."), nil
		}

		result, err := c.Farm.Command(ctx, snapshot.ID, VerbStop)
		c.ForgetNonce(nonce)

		switch {
		case err != nil:
			c.Logf("the stop for printer %s did not reach it: %v", snapshot.ID, err)

			return cardWithNote(snapshot, device, c.Guard,
				"That did not reach the printer: "+err.Error()), nil
		case !result.OK:
			reason := result.MachineReason
			if reason == "" {
				reason = "the printer gave no reason"
			}

			return cardWithNote(snapshot, device, c.Guard, "The printer refused it: "+reason), nil
		}

		c.Logf("a print on printer %s was stopped from chat %d by user %d", snapshot.ID, c.ChatID, c.User.ID)

		after, err := c.Farm.Record(ctx, snapshot.ID)
		if err != nil {
			after = device
		}

		return cardWithNote(snapshot, after, c.Guard, "Stop sent: the print on the bed is lost."), nil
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

	return cardWithNote(snapshot, device, c.Guard, note), nil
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
func cardWithNote(snapshot printer.Snapshot, device deviceapi.Device, guard *Guard, note string) Page {
	page := CardPage(snapshot, device, guard)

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
