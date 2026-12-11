package bot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/nothingmn/telegram-printer-farm/internal/faults"
	"github.com/nothingmn/telegram-printer-farm/internal/notify"
	"github.com/nothingmn/telegram-printer-farm/internal/printer"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// The machine's own dialog, answered from the chat.
//
// A printer that stops to ask something puts a dialog on its screen with the buttons
// it will accept, and the notification that says the printer needs a person carries
// those buttons. A press is not the verb itself: the message in a group is one
// person's finger on a machine everybody is watching, and the button labels are the
// machine's words for consequences this module cannot see — Ignore may mean carrying
// on with the wrong sheet on the bed. So a press draws what the label and the fault
// table say, and the answer is sent on the second press.
//
// Every check is made against the printer as it stands when the second press
// arrives: the dialog that is up now, the button at that index now, its label now,
// and whether this module may operate the printer at all. A dialog answered from a
// message a week old is a printer told to Ignore something nobody is looking at.

// dialogHashLength is how much of a label's digest a confirmation carries. Eight
// characters of hex is thirty-two bits: enough to tell one label from another on one
// dialog, short enough that the whole payload stays far inside MaxCallbackBytes.
const dialogHashLength = 8

// The sentences a dialog press answers with.
const (
	// noQuestion is what a press reads when the printer is not asking that any
	// more: somebody answered it on the machine itself, the dialog timed out, or the
	// farm moved on while the message sat in the chat. Nothing was sent either way,
	// which is the part a person needs to know.
	noQuestion = "That question is no longer on the printer. Nothing was sent."

	// questionChanged is what a confirmation reads when the machine is asking
	// something else, or the same fault with different words, by the time the second
	// press arrives. The live buttons go back underneath it, so the person can still
	// answer what is actually up.
	questionChanged = "The question changed on the printer, so nothing was sent."
)

// question is what one press found on a printer: the printer as this module sees it,
// its record as the host holds it now, the dialog that record carries, and the label
// the pressed index names.
type question struct {
	snapshot printer.Snapshot
	device   deviceapi.Device
	dialog   printer.Dialogue
	label    string
}

// AskDialog turns a press on one of the machine's buttons into a confirmation, and
// sends nothing.
//
// The confirmation is drawn in the printer's own message, which is the message the
// press was on: a card that carries the machine's buttons is the machine's message, so
// the question it earns belongs there and not in the console. It is one job on the
// send queue, because resolving the code, reading the record and editing the message
// are host and Telegram calls, and the goroutine that reads updates must not wait on
// either.
func (c *Chat) AskDialog(argument string) error {
	return c.Paint(func(ctx context.Context) (Page, error) {
		code, index, ok := splitDialogPress(argument)
		if !ok {
			return c.said(noQuestion), nil
		}

		live, refusal := c.question(ctx, code, index)
		if refusal != "" {
			return c.said(refusal), nil
		}

		if controls := c.permission(ctx, live.snapshot.ID); !controls.Offers() {
			c.Logf("a dialog answer for printer %s was not offered: this module may not operate it", live.snapshot.ID)

			return c.cardWithNote(ctx, live.snapshot, live.device, controls,
				"Nothing was sent: this bot may read this printer and not control it."), nil
		}

		if c.Pendings != nil {
			c.Pendings.Keep(c.ChatID, c.MessageID, code)
		}

		return Page{
			Screen: store.ScreenDialog,
			Text:   confirmationText(live),
			Keys:   confirmationKeys(code, index, live.label),
			Device: live.snapshot.ID,
		}, nil
	})
}

// ConfirmDialog is the second press: every check again, and then the machine's own
// button sent as the dialog action it is.
//
// The order is the safety. The dialog must still be up, the index must still name a
// button, the label there must still be the label the confirmation was drawn for,
// and the printer must still be one this module may operate — and only then is the
// verb sent, with the button and the dialog id as its two arguments. Anything that
// fails is logged with what failed and nothing reaches the printer.
//
// Every answer lands in the printer's own message, which is where the question was. A
// sentence about an outcome is drawn on the card rather than instead of it, so the
// next paint puts the card back under it: the message carries on being the machine's
// state rather than becoming a receipt somebody has to press past.
func (c *Chat) ConfirmDialog(argument string) error {
	return c.Paint(func(ctx context.Context) (Page, error) {
		code, index, hash, ok := splitConfirm(argument)
		if !ok {
			return c.said(noQuestion), nil
		}

		live, refusal := c.question(ctx, code, index)
		if refusal != "" {
			return c.said(refusal), nil
		}

		if c.Pendings != nil {
			c.Pendings.Keep(c.ChatID, c.MessageID, code)
		}

		if controls := c.permission(ctx, live.snapshot.ID); !controls.Offers() {
			c.Logf("a confirmed dialog answer for printer %s was refused: this module may not operate it", live.snapshot.ID)

			return c.cardWithNote(ctx, live.snapshot, live.device, controls,
				"Nothing was sent: this bot may read this printer and not control it."), nil
		}

		if strings.TrimSpace(live.dialog.ID) == "" {
			// The command needs an integer dialog id, and a printer that published none
			// cannot be answered. Sending an empty one is what the host calls an
			// argument that could not be read, and it reaches the person as a button
			// that did nothing.
			c.Logf("a dialog answer for printer %s was not sent: the printer published no dialog id", live.snapshot.ID)

			return c.said(noDialogID), nil
		}

		if labelHash(live.label) != hash {
			c.Logf("a dialog answer for printer %s was refused: the button at %d reads %q now and the press was drawn for another",
				live.snapshot.ID, index, live.label)

			// The live questions goes back with the machine's own keys, so the person
			// can still answer what is actually up.
			return Page{
				Screen: store.ScreenDialog,
				Text:   changedText(live),
				Keys:   notify.AttentionKeys(code, live.dialog.Buttons),
				Device: live.snapshot.ID,
			}, nil
		}

		result, err := c.Farm.CommandWith(ctx, live.snapshot.ID, VerbDialogAction, map[string]string{
			"button":    live.label,
			"dialog_id": live.dialog.ID,
		})

		switch {
		case err != nil:
			c.Logf("the dialog answer %q for printer %s did not reach it: %v", live.label, live.snapshot.ID, err)

			if isDenied(err) {
				page, _ := c.denied(ctx, live.snapshot, live.device, VerbDialogAction)

				return page, nil
			}

			return c.said(failedText(live)), nil
		case !result.OK:
			// The machine's own reason is the host's vocabulary and may carry a path
			// or a code nobody can act on from a phone; the log keeps it and the chat
			// gets a sentence.
			reason := strings.TrimSpace(result.MachineReason)
			if reason == "" {
				reason = "the printer gave no reason"
			}

			c.Logf("the dialog answer %q for printer %s was refused: %s", live.label, live.snapshot.ID, reason)

			return c.said(failedText(live)), nil
		}

		c.Logf("the dialog answer %q (%s) was sent to printer %s from chat %d by user %d",
			live.label, live.dialog.Code, live.snapshot.ID, c.ChatID, c.User.ID)

		c.noteFilamentChange(live)

		if c.Pendings != nil {
			c.Pendings.Drop(c.ChatID, c.MessageID)
		}

		// The Card key stays, because the sentence is an answer and the card is the
		// thing the person came for: one press puts it back before the next reading
		// would.
		return Page{
			Screen: store.ScreenCard,
			Text:   sentText(live),
			Keys:   keyboard([]telegram.InlineKeyboardButton{btn("Card", "c:"+code)}),
			Device: live.snapshot.ID,
		}, nil
	})
}

// RestoreDialog puts the question back on the message a Cancel was pressed on.
//
// It reads the printer again rather than redrawing the message it was drawn from: by
// now the machine may be asking something else, and a restored message with the
// buttons of a question that is over is a trap. Which printer it is comes from the
// message itself — a printer's message knows its printer across a restart, which the
// note this used to keep in memory did not — and the note is only the fallback for a
// message this process did not draw.
func (c *Chat) RestoreDialog() error {
	return c.Paint(func(ctx context.Context) (Page, error) {
		code := ""

		if device := c.device(); device != "" {
			code = Code(device)
		} else if c.Pendings != nil {
			if held, known := c.Pendings.Take(c.ChatID, c.MessageID); known {
				code = held
			}
		}

		if code == "" {
			return Page{
				Screen: store.ScreenCard,
				Text:   restoreUnknown,
				Keys:   keyboard([]telegram.InlineKeyboardButton{back("fl", "‹ Farm")}),
				Device: c.device(),
			}, nil
		}

		snapshot, seen := Resolve(code, c.Farm.Snapshots())
		if !seen {
			return gonePage(c.FarmName, ""), nil
		}

		device, err := c.Farm.Record(ctx, snapshot.ID)
		if err != nil {
			c.Logf("printer %s could not be read to put its question back: %v", snapshot.ID, err)

			if c.Pendings != nil {
				c.Pendings.Keep(c.ChatID, c.MessageID, code)
			}

			return c.said(noQuestion), nil
		}

		dialog := printer.DialogueOf(device.State)
		if !dialog.AsksAnything() || len(dialog.Buttons) == 0 {
			return c.said(noQuestion), nil
		}

		return Page{
			Screen: store.ScreenDialog,
			Text:   notify.AttentionText(nameOf(snapshot), dialog.Code, dialog.Words(), dialog.Buttons),
			Keys:   notify.AttentionKeys(code, dialog.Buttons),
			Device: snapshot.ID,
		}, nil
	})
}

// said is one sentence in the message the press came on, with no keys under it.
//
// It is the answer to a press that found nothing to ask about or nothing to send, and
// it is drawn as the card's screen with the sentence instead of the card: the next
// paint puts the card back, so a message that answered a stale button carries on being
// the machine's state rather than stopping at a receipt. Device is the message's own
// printer, so the sentence lands where the press was and never in the console.
func (c *Chat) said(text string) Page {
	return Page{
		Screen: store.ScreenCard,
		Text:   text,
		Keys:   clearKeys(),
		Device: c.device(),
	}
}

// noteFilamentChange writes down that this module itself asked this printer for a
// filament change, when the machine's button it sent was one whose label names a
// change.
//
// It is the only way a screen can say why a printer is BUSY. The machine publishes
// no job at all while it changes filament, and nothing in the tree tells that apart
// from heating, mesh levelling or calibration — so this module records its own act
// instead of guessing at the machine's. A write that fails is logged and not
// answered: the answer has already reached the printer, and the cost is one line
// that does not appear.
func (c *Chat) noteFilamentChange(live question) {
	if !namesFilamentChange(live.label, live.dialog.Code) || c.Store == nil {
		return
	}

	at := c.Now.UTC()

	if err := c.Update(func(doc *store.Document) error {
		doc.NoteFilamentAsked(live.snapshot.ID, at)

		return nil
	}); err != nil {
		c.Logf("what this module asked printer %s for was not written down: %v", live.snapshot.ID, err)
	}
}

// restoreUnknown is what a Cancel reads when this process does not know which printer
// the confirmation was about: a restart, or a message from a release that did not keep
// the note. It sends nothing and points at the one screen that still answers.
const restoreUnknown = "Nothing was sent. Open the printer's card to see what it is asking now."

// question reads the printer behind a press and answers the dialog it is carrying
// now, or the sentence the chat reads when there is nothing to answer.
func (c *Chat) question(ctx context.Context, code string, index int) (question, string) {
	snapshot, known := Resolve(code, c.Farm.Snapshots())
	if !known {
		c.Logf("a dialog press named printer code %q, which is not a printer this module can see", code)

		return question{}, noQuestion
	}

	device, err := c.Farm.Record(ctx, snapshot.ID)
	if err != nil {
		c.Logf("printer %s could not be read for a dialog press: %v", snapshot.ID, err)

		return question{}, "The printer's record could not be read, so nothing was sent."
	}

	dialog := printer.DialogueOf(device.State)
	if !dialog.AsksAnything() || len(dialog.Buttons) == 0 {
		c.Logf("a dialog press for printer %s found no dialog on it", snapshot.ID)

		return question{}, noQuestion
	}

	if index < 0 || index >= len(dialog.Buttons) {
		c.Logf("a dialog press named button %d on printer %s, which offers %d", index, snapshot.ID, len(dialog.Buttons))

		return question{}, noQuestion
	}

	label := strings.TrimSpace(dialog.Buttons[index])
	if label == "" {
		return question{}, noQuestion
	}

	return question{snapshot: snapshot, device: device, dialog: dialog, label: label}, ""
}

// confirmationText is the question a first press earns: the label in the machine's
// own words, the printer, and what the fault table says is wrong.
// noDialogID is what a person is told when the printer is asking something it gave no
// id for: the answer cannot be sent, so it is not offered as though it could.
const noDialogID = "That question cannot be answered from here: the printer did not say which question it is. Answer it on the printer."

func confirmationText(live question) string {
	return strings.Join([]string{
		live.label + " on " + nameOf(live.snapshot) + "?",
		consequence(live.dialog.Code),
		"Nothing is sent until Confirm is pressed.",
	}, "\n\n")
}

// consequence is what the printer says is wrong, in this module's own words.
//
// The sentence comes from the fault table and from nowhere else: a code it carries
// is described in the words an operator reading a phone can act on, and a code it does
// not carry is said to be one this build has no sentence for — never guessed at, and
// never written here for one particular code.
func consequence(code string) string {
	said, known := faults.Say(strings.TrimSpace(code))
	if !known {
		return "The printer is asking something this build has no sentence for."
	}

	return fmt.Sprintf("The printer is saying %s (%s).", said, strings.TrimSpace(code))
}

// confirmationKeys is the confirmation's two steps: the label itself as the key that
// answers the machine, and a Cancel that puts the question back.
//
// Both Confirm and the label carry the same payload, because they are the same act
// and the label is what a person reads before pressing either. The hash in it is of
// the label the confirmation was drawn for, so a second press on a message whose
// question has moved on is refused rather than sent.
func confirmationKeys(code string, index int, label string) *telegram.InlineKeyboardMarkup {
	data := fmt.Sprintf("dy:%s:%d:%s", code, index, labelHash(label))

	// Two buttons, and the label travels inside the one that answers.
	//
	// This used to be three: a Confirm and the bare label side by side, both carrying
	// the same answer, with Cancel underneath. A machine that offers Abort put "Abort"
	// next to "Confirm", which reads as aborting the print rather than as the button
	// that sends Abort, and gave a person two keys doing one thing.
	return keyboard(
		[]telegram.InlineKeyboardButton{btn("Confirm "+clipText(label, 32), data), btn("Cancel", "dn")},
	)
}

// sentText is what a message reads once the printer has taken the answer.
func sentText(live question) string {
	return live.label + " sent to " + nameOf(live.snapshot) + ".\n\n" +
		"The card shows what the printer does next."
}

// failedText is what a message reads when the answer did not reach the printer. The
// host's own words stay in the log: they name a path or a code, and neither is
// something a person can act on from a phone.
func failedText(live question) string {
	return "Nothing was sent: the answer did not reach " + nameOf(live.snapshot) +
		".\n\nThe log has what went wrong."
}

// changedText is what a confirmation reads when the machine is asking something else
// by the time it is pressed.
func changedText(live question) string {
	return "The question changed on " + nameOf(live.snapshot) + ". Nothing was sent.\n\n" +
		notify.AttentionText(nameOf(live.snapshot), live.dialog.Code, live.dialog.Words(), live.dialog.Buttons)
}

// labelHash is eight characters of a digest of one button's label, which is what tells
// this build that the press was drawn for the question that is still up.
func labelHash(label string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(label)))

	return hex.EncodeToString(sum[:])[:dialogHashLength]
}

// clearKeys is an edit that takes a message's buttons away: the question it offered
// is over, and a key that answers nothing is worse than no key.
func clearKeys() *telegram.InlineKeyboardMarkup {
	return &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{}}
}

// splitDialogPress reads a dq argument: the printer's short code and the button's
// place in the list the machine sent.
func splitDialogPress(argument string) (string, int, bool) {
	code, rest, found := strings.Cut(strings.TrimSpace(argument), ":")
	if !found || code == "" {
		return "", 0, false
	}

	index, err := strconv.Atoi(rest)
	if err != nil || index < 0 {
		return "", 0, false
	}

	return code, index, true
}

// splitConfirm reads a dy argument: the code, the index, and the hash of the label the
// confirmation was drawn for.
func splitConfirm(argument string) (string, int, string, bool) {
	code, rest, found := strings.Cut(strings.TrimSpace(argument), ":")
	if !found || code == "" {
		return "", 0, "", false
	}

	held, hash, found := strings.Cut(rest, ":")
	if !found || len(hash) != dialogHashLength {
		return "", 0, "", false
	}

	index, err := strconv.Atoi(held)
	if err != nil || index < 0 {
		return "", 0, "", false
	}

	return code, index, hash, true
}

// Pendings remembers, per chat and message, which printer's dialog a confirmation is
// about, so Cancel can put the question back.
//
// It is memory and not a record, on purpose: the confirmation is a message in a chat
// and the thing it is about is a dialog that may already be gone. A restart loses it,
// and a Cancel after one says so rather than guessing at a printer.
type Pendings struct {
	mu   sync.Mutex
	held map[string]string
}

// NewPendings builds the memory a runner keeps for every chat it speaks in.
func NewPendings() *Pendings { return &Pendings{held: map[string]string{}} }

// Keep notes which printer a message's confirmation is about.
func (p *Pendings) Keep(chatID, messageID int64, code string) {
	if p == nil || code == "" {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.held[p.key(chatID, messageID)] = code
}

// Take answers which printer a message's confirmation is about, and forgets it.
func (p *Pendings) Take(chatID, messageID int64) (string, bool) {
	if p == nil {
		return "", false
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	code, known := p.held[p.key(chatID, messageID)]
	delete(p.held, p.key(chatID, messageID))

	return code, known
}

// Drop forgets one, after the answer was sent.
func (p *Pendings) Drop(chatID, messageID int64) {
	if p == nil {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	delete(p.held, p.key(chatID, messageID))
}

// key is one message in one chat. A message id is unique per chat and not across
// chats, so both halves are in it.
func (p *Pendings) key(chatID, messageID int64) string {
	return fmt.Sprintf("%d:%d", chatID, messageID)
}
