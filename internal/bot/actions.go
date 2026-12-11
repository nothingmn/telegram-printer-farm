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

// Pause and Resume ask before they act, exactly as Stop does.
//
// They are reversible, and that used to be the reason they moved a machine on one
// tap. A review refused it: in a group chat the button is one person's finger on a
// machine everybody is watching, and a pause nobody meant is a print stopped
// mid-layer while the person who pressed it was reading for something else. So both
// draw a confirmation, and the press behind it is judged against the state the
// printer is in *now* rather than the state that drew the button.
func (c *Chat) AskPause(code string) error { return c.ask(code, VerbPause) }

// AskResume is the other half of AskPause.
func (c *Chat) AskResume(code string) error { return c.ask(code, VerbResume) }

// confirmable reports whether a verb may be sent from a confirmation button.
//
// It is a whitelist and not a check that the verb is non-empty: a confirmation is
// minted by this module, so a nonce naming anything else is one the module did not
// write or has since stopped honouring.
func confirmable(verb string) bool {
	return verb == VerbPause || verb == VerbResume || verb == VerbStop || verb == VerbReset
}

// The bounded wait after a verb the host accepted.
//
// A printer does not acknowledge a pause in the same breath as it receives one:
// it finishes what it is doing, writes the state and publishes it, and a module
// that read the record once and drew it would show PRINTING and [Pause] for a
// pause that had already been accepted — the operator's own defect, measured on
// the live bot. So the record is read again, half a second apart, until the state
// word actually differs, and the card is drawn from that read.
//
// The wait is five seconds rather than the one it used to be, and the operator's
// own printer is why. A stop sent during a filament change was taken by the host and
// the machine sat on PRINTING for minutes: a second of doubt caught a pause and told
// him nothing about a stop, and the sentence the card drew blamed this module for a
// printer that was deciding for itself. The host gives a call into this module ten
// seconds, so five is inside the budget, and the wait stays on the send queue rather
// than on the poll goroutine because a queue that slept longer would hold every other
// chat's message.
const (
	// verbConfirmWindow is the whole of the wait after a verb: ten gaps of half a
	// second, which is five seconds spent between the press and the card.
	verbConfirmWindow = 10 * verbConfirmGap

	// verbConfirmGap is the wait between two of those reads.
	verbConfirmGap = 500 * time.Millisecond
)

// awaitState re-reads a printer's record until its state word differs from the one
// a verb was sent in, and answers the freshest record it read and whether it saw
// the change.
//
// The wait is bounded: verbConfirmWindow, one read every verbConfirmGap. A printer
// that never moves on is painted as it was, with a sentence naming the word it is
// still reporting — the verb was accepted by the host and that is not the same thing
// as a state that changed, and a card that claimed otherwise would be inventing a
// fact.
func (c *Chat) awaitState(ctx context.Context, deviceID, from string) (deviceapi.Device, bool) {
	held, err := c.Farm.Record(ctx, deviceID)
	if err != nil {
		return held, false
	}

	for waited := time.Duration(0); waited < verbConfirmWindow; waited += verbConfirmGap {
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

	return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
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
func (c *Chat) AskStop(code string) error { return c.ask(code, VerbStop) }

// AskReset draws the confirmation for the one verb that is not the state table's.
//
// A printer that advertises reset_printer and looks wedged is offered a way out of a
// firmware that has stopped listening, and it asks first like every other verb —
// because this is the one that gives up the print on the bed with nothing to resume.
func (c *Chat) AskReset(code string) error { return c.ask(code, VerbReset) }

// ask draws the confirmation for one verb, and sends nothing.
//
// Every verb the card offers goes through here, which is the rule the review asked
// for: pause and resume used to move a machine on the first tap, and a reversible
// verb is still one person's decision about a machine the whole group is watching.
// The confirmation carries who asked, which print, and a nonce that dies unused.
func (c *Chat) ask(code, verb string) error {
	return c.Paint(func(ctx context.Context) (Page, error) {
		snapshot, known := Resolve(code, c.Farm.Snapshots())
		if !known {
			// The code names no printer this module can see, so the page cannot be
			// posted to a printer the code named. The message the press arrived on
			// still knows which machine it is about, and that is where a person is
			// looking: the confirmation becomes the sentence in the same message
			// rather than appearing in the console under it.
			return gonePage(c.FarmName, c.device()), nil
		}

		device, err := c.Farm.Record(ctx, snapshot.ID)
		if err != nil {
			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"The printer's record could not be read, so nothing can be confirmed."), nil
		}

		if controls := c.permission(ctx, snapshot.ID); !controls.Offers() {
			c.Logf("a %s for printer %s was not offered: this module may not operate it",
				shortVerb(verb), snapshot.ID)

			return c.cardWithNote(ctx, snapshot, device, controls,
				"There is nothing to confirm: this bot may read this printer and not control it."), nil
		}

		state := stateOf(device)

		// Reset is offered on this process's own reading of a wedged machine rather
		// than on the state table, which does not carry it: the platform advertises
		// the verb, and what makes it safe to send is the print having stopped moving.
		if verb == VerbReset {
			if !c.resetStuck(snapshot, device) {
				c.Logf("a reset for printer %s was not offered: it does not look stuck", snapshot.ID)

				return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
					"There is nothing to reset: the printer does not look stuck."), nil
			}
		} else if !c.Guard.AcceptsVerb(device.Capabilities, device.Driver, state, verb) {
			reason := c.Guard.Why(device.Driver, state, device.Capabilities, verb)
			c.Logf("a %s was not offered: printer %s: %s", shortVerb(verb), snapshot.ID, reason)

			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"There is nothing to "+verbInSentence(verb)+": "+reason), nil
		}

		jobs, err := c.Farm.Jobs(ctx, snapshot.ID)
		if err != nil {
			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"The print on the printer could not be read, so nothing can be confirmed."), nil
		}

		confirmation := store.Confirmation{
			ChatID:   c.ChatID,
			UserID:   c.User.ID,
			DeviceID: snapshot.ID,
			JobID:    currentJob(jobs),
			Verb:     verb,
		}

		var nonce string

		err = c.Update(func(doc *store.Document) error {
			var inner error

			nonce, inner = doc.AddConfirmation(confirmation, c.Now.UTC())

			return inner
		})
		if err != nil {
			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"A confirmation could not be prepared, so nothing was sent."), nil
		}

		return ConfirmPage(snapshot, device, nonce, verb), nil
	})
}

// ConfirmVerb is the press on [Pause it], [Resume it] or [Stop it]: every check
// the nonce exists for, and then the verb it was minted for.
//
// The order is the whole of the safety here. The nonce must be one this module
// holds, unexpired, minted for this chat, and minted for the print the printer is
// running *now* — and the verb is re-checked against live state immediately
// before it is sent, never against the state that drew the button. Anything that
// fails is logged with which check failed and the confirmation is dropped, so a
// second press cannot succeed where the first was refused.
func (c *Chat) ConfirmVerb(nonce string) error {
	return c.Paint(func(ctx context.Context) (Page, error) {
		doc := c.Doc()

		confirmation, known := doc.ConfirmationByNonce(nonce)
		if !known {
			c.Logf("a confirmation with an unknown nonce was refused: chat %d, user %d, nonce %q",
				c.ChatID, c.User.ID, nonce)

			return c.staleStop(ctx, "That confirmation is no longer one this bot stands behind. Nothing was sent.")
		}

		verb := confirmation.Verb

		switch {
		case confirmation.ChatID != c.ChatID:
			c.Logf("a confirmation was refused because it was minted for chat %d and pressed in %d",
				confirmation.ChatID, c.ChatID)
			c.ForgetNonce(nonce)

			return c.staleStop(ctx, "That confirmation belongs to another chat. Nothing was sent.")
		case confirmation.UserID != c.User.ID:
			// A confirmation is one person's decision. In a group the button is visible
			// to everybody, so the press is answered against who asked, not against who
			// happened to tap it.
			c.Logf("a %s confirmation asked for by user %d was pressed by user %d in chat %d: refused",
				shortVerb(verb), confirmation.UserID, c.User.ID, c.ChatID)
			c.ForgetNonce(nonce)

			return c.staleStop(ctx, "That confirmation was asked for by somebody else. Nothing was sent.")
		case confirmation.Expired(c.Now.UTC()):
			c.Logf("a %s confirmation was refused because it expired %s ago",
				shortVerb(verb),
				c.Now.Sub(confirmation.IssuedAt.Add(store.ConfirmationTTL)).Round(1e9))
			c.ForgetNonce(nonce)

			return c.staleStop(ctx, "That confirmation expired. Nothing was sent; ask again if you still mean it.")
		case !confirmable(verb):
			c.Logf("a confirmation nonce minted for %q was pressed", verb)
			c.ForgetNonce(nonce)

			return c.staleStop(ctx, "That button was not for a command this bot sends. Nothing was sent.")
		}

		snapshot, seen := find(confirmation.DeviceID, c.Farm.Snapshots())
		if !seen {
			c.ForgetNonce(nonce)

			// The nonce still names the printer, even though the fleet no longer
			// does, so the sentence goes in that printer's message: the person
			// pressed a key under a card, and the answer belongs under it.
			return gonePage(c.FarmName, confirmation.DeviceID), nil
		}

		device, err := c.Farm.Record(ctx, snapshot.ID)
		if err != nil {
			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"The printer's record could not be read, so nothing was sent."), nil
		}

		if controls := c.permission(ctx, snapshot.ID); !controls.Offers() {
			c.Logf("a confirmed %s for printer %s was refused: this module may not operate it",
				shortVerb(verb), snapshot.ID)
			c.ForgetNonce(nonce)

			return c.cardWithNote(ctx, snapshot, device, controls,
				"Nothing was sent: this bot may read this printer and not control it."), nil
		}

		state := stateOf(device)

		// The question a Reset confirmation answers is whether the printer still looks
		// wedged, and it is asked again here rather than trusted from the card that drew
		// the button — the same discipline as answering a dialog.
		if verb == VerbReset && !c.resetStuck(snapshot, device) {
			c.Logf("a confirmed reset was refused: printer %s no longer looks stuck", snapshot.ID)
			c.ForgetNonce(nonce)

			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"The question changed on the printer: it no longer looks stuck, so nothing was sent."), nil
		}

		if verb != VerbReset && !c.Guard.AcceptsVerb(device.Capabilities, device.Driver, state, verb) {
			reason := c.Guard.Why(device.Driver, state, device.Capabilities, verb)
			c.Logf("a confirmed %s was refused: printer %s: %s", shortVerb(verb), snapshot.ID, reason)
			c.ForgetNonce(nonce)

			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"Nothing was sent: "+reason), nil
		}

		jobs, err := c.Farm.Jobs(ctx, snapshot.ID)
		if err != nil {
			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"The print on the printer could not be read, so nothing was sent."), nil
		}

		if now := currentJob(jobs); now != confirmation.JobID {
			c.Logf("a confirmation was refused because it was minted for job %q and the printer is running %q",
				confirmation.JobID, now)
			c.ForgetNonce(nonce)

			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"The printer is not running the print that confirmation was for. Nothing was sent."), nil
		}

		result, err := c.Farm.Command(ctx, snapshot.ID, verb)
		c.ForgetNonce(nonce)

		switch {
		case err != nil:
			c.Logf("the %s for printer %s did not reach it: %v", shortVerb(verb), snapshot.ID, err)

			if isDenied(err) {
				return c.denied(ctx, snapshot, device, verb)
			}

			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"That did not reach the printer."), nil
		case !result.OK:
			reason := result.MachineReason
			if reason == "" {
				reason = "the printer gave no reason"
			}

			return c.cardWithNote(ctx, snapshot, device, c.permission(ctx, snapshot.ID),
				"The printer refused it: "+reason), nil
		}

		c.Logf("a %s was sent to printer %s from chat %d by user %d", shortVerb(verb), snapshot.ID, c.ChatID, c.User.ID)

		// The verb is on its way and the printer has not been seen to act on it. That
		// is written down per printer, so a card drawn again while the wait is running
		// still says what is being waited for instead of looking like a press that did
		// nothing.
		c.Outstanding.Note(snapshot.ID, verb, state, c.Now)

		// The printer moves a moment after the host takes the verb rather than in
		// the same breath: what changes then is the state word, and the card is
		// drawn from the state it has reached rather than the one it was sent from.
		after, confirmed := c.awaitState(ctx, snapshot.ID, state)

		if confirmed {
			c.Outstanding.Done(snapshot.ID)
		}

		note := verbWord(verb) + " sent."
		if verb == VerbStop {
			note = "Stop sent: the print on the bed is lost."
		}

		if !confirmed {
			c.Logf("the %s for printer %s was accepted and the printer still reports %q",
				shortVerb(verb), snapshot.ID, state)

			note = notMovedNote(verb, after)
		}

		return c.cardWithNote(ctx, snapshot, after, c.permission(ctx, snapshot.ID), note), nil
	})
}

// staleStop paints the card again with the sentence about a refused
// confirmation, and falls back to a plain page when the printer cannot be read.
//
// The printer is the one whose message the confirmation was pressed on, read from the
// message itself rather than from a note in memory: a card that has been reposted
// since the confirmation was drawn still knows which machine it is about, and a
// restart no longer costs the person the way back to it.
func (c *Chat) staleStop(ctx context.Context, note string) (Page, error) {
	device := c.device()

	if c.Board == nil || device == "" {
		return Page{Screen: store.ScreenFleet, Text: note, Keys: keyboard([]telegram.InlineKeyboardButton{back("fl", "")})}, nil
	}

	snapshot, seen := find(device, c.Farm.Snapshots())
	if !seen {
		return gonePage(c.FarmName, device), nil
	}

	record, err := c.Farm.Record(ctx, snapshot.ID)
	if err != nil {
		return Page{Screen: store.ScreenFleet, Text: note, Keys: keyboard([]telegram.InlineKeyboardButton{back("fl", "")})}, nil
	}

	return c.cardWithNote(ctx, snapshot, record, c.permission(ctx, snapshot.ID), note), nil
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
//
// It is the chat's own method rather than a free function because a card is drawn
// from the readings and from what this module remembers, and the memory is the
// chat's store.
func (c *Chat) cardWithNote(ctx context.Context, snapshot printer.Snapshot, device deviceapi.Device,
	controls Controls, note string,
) Page {
	page := CardPage(snapshot, device, c.Guard, controls, c.Now, recallOf(c.Doc()), c.facts(snapshot))

	if note != "" {
		page.Text = note + "\n\n" + page.Text
	}

	return page
}

// notMovedNote is what a card says when the host took a verb and the printer went on
// reporting the state it was sent from.
//
// It names the word the printer is reporting now rather than this module's doubt,
// because the doubt is not this module's. The operator asked which side was at fault
// when a stop sat on PRINTING for minutes: the answer was the printer, and "has not
// confirmed it yet" read as a module that did not know what it had done. A printer
// that published no word at all is said to have published none, rather than being
// given one.
func notMovedNote(verb string, after deviceapi.Device) string {
	said := "the printer published no state word, so there is no telling whether it moved"
	if word := strings.TrimSpace(stateOf(after)); word != "" {
		said = "the printer still says " + word
	}

	note := verbWord(verb) + " sent · " + said

	if verb == VerbStop {
		note += ". The print on the bed is lost."
	}

	return note + "."
}

// resetStuck reports whether this card may offer [Reset]: the printer declares the
// verb, and this process's own two readings say the machine is wedged.
//
// The capability is checked here as well as where the key is drawn, because a press
// can arrive from a message drawn before the printer stopped declaring it, and a verb
// a printer does not advertise is not one this module sends.
func (c *Chat) resetStuck(snapshot printer.Snapshot, device deviceapi.Device) bool {
	if !holds(device.Capabilities, VerbReset) {
		return false
	}

	return c.facts(snapshot).Stuck
}

// facts is what this process remembers about one printer, in the shape a card needs
// it, and empty on a handler built without that memory.
func (c *Chat) facts(snapshot printer.Snapshot) Facts {
	if c.Outstanding == nil {
		return Facts{}
	}

	return c.Outstanding.Facts(snapshot, c.Now)
}

// gonePage is what a button for a printer that has left the farm answers with.
//
// It is drawn in that printer's own message rather than in the console, because that
// is where the person was looking when they pressed: the card has become a card of a
// machine that is no longer there, and the message stays where it was, saying so.
func gonePage(farmName, deviceID string) Page {
	return Page{
		Screen: store.ScreenGone,
		Text: farmName + " — that printer is not one I can see any more.\n\n" +
			"Nothing was sent. The fleet below is what this module may see now.",
		Keys:   keyboard([]telegram.InlineKeyboardButton{btn("‹ Fleet", "fl")}),
		Device: deviceID,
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

// verbInSentence is a verb as the object of a sentence: "there is nothing to pause".
// It is the same word as verbWord in lower case, so the screen and the log agree.
func verbInSentence(verb string) string { return strings.ToLower(verbWord(verb)) }

// verbWord is a verb as a sentence starts with it.
func verbWord(verb string) string {
	switch verb {
	case VerbPause:
		return "Pause"
	case VerbResume:
		return "Resume"
	case VerbStop:
		return "Stop"
	case VerbReset:
		return "Reset"
	}

	return fmt.Sprintf("%q", verb)
}
