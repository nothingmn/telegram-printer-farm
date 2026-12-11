package bot

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/nothingmn/telegram-printer-farm/internal/store"
	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// The callback_data this bot's buttons carry.
//
// Two rules decide every one of them. callback_data is capped at 64 bytes and a
// printer's name is not, so a button displays the name and carries a short stable
// id — never a name, never a path, never a device id, which is 36 bytes of
// somebody's database. And the payload is a verb and an argument rather than a
// sentence, because a button pressed a week after it was drawn is a message from
// the past and everything it means has to be checked again.
const (
	// cbFleet shows the fleet.
	cbFleet = "fl"
	// cbJobs shows the ended prints.
	cbJobs = "jb"
	// cbAlerts shows this chat's volume.
	cbAlerts = "al"
	// cbPeople shows the admin screen.
	cbPeople = "pp"
	// cbHelp shows help.
	cbHelp = "hp"
	// cbRefresh redraws the screen this chat's message is already on.
	cbRefresh = "rf"
	// cbCard opens one printer: "c:<code>".
	cbCard = "c"
	// cbPause sends pause_print: "pa:<code>".
	cbPause = "pa"
	// cbResume sends resume_print: "rs:<code>".
	cbResume = "rs"
	// cbStop draws the confirmation: "st:<code>".
	cbStop = "st"
	// cbStopYes confirms it: "sy:<nonce>".
	cbStopYes = "sy"
	// cbStopNo goes back to the card: "sn".
	cbStopNo = "sn"
	// cbReset draws the confirmation for a wedged printer: "rq:<code>". It is an
	// admin's act because the print on the bed is lost whatever the machine was
	// doing, and a member already has Stop for that.
	cbReset = "rq"
	// cbResetYes confirms it: "ry:<nonce>". It carries its own word rather than
	// reusing sy, so the press is answered as the admin act it is.
	cbResetYes = "ry"
	// cbMute mutes one printer in this chat: "mt:<code>".
	cbMute = "mt"
	// cbPerson shows one admitted person: "pm:<id>".
	cbPerson = "pm"
	// cbRemove takes one off the list: "prm:<id>".
	cbRemove = "prm"
	// cbLetIn admits one waiting person: "lt:<id>".
	cbLetIn = "lt"
	// cbDeny refuses one: "ny:<id>". It carries `ny` because a dialog's Cancel is
	// `dn`, and one closed set of payloads cannot spend a verb twice: a press is
	// read as a verb and an argument, and two meanings for one word is a button
	// whose effect depends on which release drew it.
	cbDeny = "ny"
	// cbVolume sets this chat's volume: "alv:<all|errors|off>".
	cbVolume = "alv"
	// cbAlertsMute mutes or unmutes one printer from the alerts screen:
	// "am:<code>". It is the mute this chat already holds, not a second one.
	cbAlertsMute = "am"
	// cbDialogAsk answers the machine's own dialog with the button a person
	// pressed on the needs-you message: "dq:<code>:<index>". The index is the
	// button's place in the list the printer sent, because the label is the
	// machine's and is not bounded.
	cbDialogAsk = "dq"
	// cbDialogYes is the second press, on the confirmation that press drew:
	// "dy:<code>:<index>:<hash>". The hash is of the label the confirmation was
	// drawn for, so a question that has moved on is refused rather than answered.
	cbDialogYes = "dy"
	// cbDialogNo puts the question back: "dn".
	cbDialogNo = "dn"
)

// MaxCallbackBytes is what Telegram carries in one button. A test holds every
// payload this bot can emit to it.
const MaxCallbackBytes = 64

// pressed answers a button press.
//
// The press is answered before any of the work, because Telegram shows a spinner
// on the presser's phone until it is, and the answer carries what happened when
// that is known without a host call. Everything else — a read, a command, a
// repaint — is handed to the queue, so a press never waits on a printer on the
// goroutine that reads updates.
func (r *Runner) pressed(ctx context.Context, press *telegram.CallbackQuery) {
	if press.Message == nil {
		r.answer(ctx, press.ID, "That button is not in a chat I can answer in.", false)

		return
	}

	// A bot is not a person: a press this module never offered, arriving from one,
	// is dropped rather than answered or dored.
	if press.From.IsBot || press.From.ID == 0 {
		r.logf("a press from a bot (%d) in chat %d was dropped", press.From.ID, press.Message.Chat.ID)

		return
	}

	chat := r.chatOf(press.Message.Chat.ID, press.Message.MessageID, press.From, nil)

	// A press is a person talking to the bot as surely as a message is, and a one-to-one
	// chat is answered where they are looking: a screen that belongs to the console is
	// posted fresh there rather than edited three screens up. A press that lands on a
	// printer's own message is still an edit of it, wherever it came from.
	chat.Fresh = press.Message.Chat.Type == "private"

	// What Telegram says about a person is fresher than anything the store holds.
	r.profiles.Learn(press.From)

	// A button press is a message, and a stranger is a stranger however they
	// arrived. The door records the request and tells the admins; the press
	// itself is refused.
	if !r.auth.Allowed(press.From.ID) {
		said := ""
		if r.door != nil {
			said = r.door.Ask(press.From, press.Message.Chat)
		}

		r.logf("a button press arrived from user %d, who is not on the list", press.From.ID)
		r.answer(ctx, press.ID, firstLine(said, "You are not on this bot's list."), true)

		return
	}

	// A press binds the chat too, for the same reason a message does — and only for
	// an admin, for the same reason.
	if chat.Doc().IsAdmin(press.From.ID) {
		r.bindChat(press.Message.Chat)
	}

	verb, argument := splitCallback(press.Data)

	// Every admin action re-checks the store as it stands now, never the state
	// that drew the button.
	if isAdminAction(verb) && !chat.Doc().IsAdmin(press.From.ID) {
		r.logf("user %d pressed an admin button (%s) and is not an admin; refused", press.From.ID, verb)
		r.answer(ctx, press.ID, "Only an admin may do that.", true)

		return
	}

	if said, ok := r.route(ctx, chat, verb, argument); ok {
		r.answer(ctx, press.ID, said, false)

		return
	}

	r.logf("a button press carried %q, which this release does not know", press.Data)
	r.answer(ctx, press.ID, "That button is not one this release knows.", false)
}

// route runs one button and answers what to tell the presser, and whether the
// payload was one this bot knows at all.
func (r *Runner) route(ctx context.Context, chat *Chat, verb, argument string) (string, bool) {
	switch verb {
	case cbFleet:
		return "The fleet.", r.done(chat, func() error { return fleet(ctx, chat) })
	case cbRefresh:
		return "Refreshed.", r.done(chat, func() error { return refresh(chat) })
	case cbJobs:
		return "The prints that ended.", r.done(chat, func() error { return jobs(ctx, chat) })
	case cbAlerts:
		return "Alerts.", r.done(chat, func() error { return alerts(ctx, chat) })
	case cbHelp:
		return "Help.", r.done(chat, func() error { return help(ctx, chat) })
	case cbPeople:
		if !chat.Doc().IsAdmin(chat.User.ID) {
			r.logf("user %d pressed /people and is not an admin; refused", chat.User.ID)

			return "Only an admin may see that.", true
		}

		return "People.", r.done(chat, func() error { return people(ctx, chat) })
	case cbCard:
		return "Here it is.", r.done(chat, func() error { return card(chat, argument) })
	case cbPause:
		return "Read it before you press.", r.done(chat, func() error { return chat.AskPause(argument) })
	case cbResume:
		return "Read it before you press.", r.done(chat, func() error { return chat.AskResume(argument) })
	case cbStop:
		return "Read it before you press.", r.done(chat, func() error { return chat.AskStop(argument) })
	case cbStopYes:
		return "Doing it.", r.done(chat, func() error { return chat.ConfirmVerb(argument) })
	case cbStopNo:
		return "Nothing sent.", r.done(chat, func() error { return refresh(chat) })
	case cbReset:
		return "Read it before you press.", r.done(chat, func() error { return chat.AskReset(argument) })
	case cbResetYes:
		return "Doing it.", r.done(chat, func() error { return chat.ConfirmVerb(argument) })
	case cbMute:
		return "Muted.", r.done(chat, func() error { return mute(chat, argument) })
	case cbVolume:
		return "Saved.", r.done(chat, func() error { return setVolume(chat, argument) })
	case cbAlertsMute:
		return "Saved.", r.done(chat, func() error { return toggleMute(chat, argument) })
	case cbDialogAsk:
		return "Checking the printer.", r.done(chat, func() error { return chat.AskDialog(argument) })
	case cbDialogYes:
		return "Doing it.", r.done(chat, func() error { return chat.ConfirmDialog(argument) })
	case cbDialogNo:
		return "Nothing sent.", r.done(chat, func() error { return chat.RestoreDialog() })
	case cbPerson:
		id, err := strconv.ParseInt(argument, 10, 64)
		if err != nil || id == 0 {
			return "That is not a person.", true
		}

		return "Here they are.", r.done(chat, func() error { return personPage(chat, id) })
	case cbRemove:
		id, err := strconv.ParseInt(argument, 10, 64)
		if err != nil || id == 0 {
			return "That is not a person.", true
		}

		return "Removed.", r.done(chat, func() error { return removePerson(chat, id) })
	case cbLetIn:
		id, err := strconv.ParseInt(argument, 10, 64)
		if err != nil || id == 0 {
			return "That is not a person.", true
		}

		return "Let in.", r.done(chat, func() error { return letIn(chat, id) })
	case cbDeny:
		id, err := strconv.ParseInt(argument, 10, 64)
		if err != nil || id == 0 {
			return "That is not a person.", true
		}

		return "Denied.", r.done(chat, func() error { return deny(chat, id) })
	}

	return "", false
}

// done runs one button's work and answers whether it could be handed over.
func (r *Runner) done(chat *Chat, run func() error) bool {
	if err := run(); err != nil {
		r.logf("a button in chat %d did not work: %v", chat.ChatID, err)
	}

	return true
}

// isAdminAction reports whether a payload is one only an admin may use.
func isAdminAction(verb string) bool {
	switch verb {
	case cbPeople, cbPerson, cbRemove, cbLetIn, cbDeny, cbDialogAsk, cbDialogYes, cbReset, cbResetYes:
		return true
	}

	return false
}

// splitCallback reads "pa:ab12cd34" as "pa" and "ab12cd34".
func splitCallback(data string) (string, string) {
	verb, argument, found := strings.Cut(strings.TrimSpace(data), ":")
	if !found {
		return verb, ""
	}

	return verb, argument
}

// answer clears the spinner on a press, and says what happened when there is
// something to say.
func (r *Runner) answer(ctx context.Context, id, text string, alert bool) {
	if id == "" {
		return
	}

	answer := telegram.AnswerCallbackQueryParams{CallbackQueryID: id, Text: text, ShowAlert: alert}

	if err := r.client.AnswerCallbackQuery(ctx, answer); err != nil {
		r.logf("a button press was not answered: %v", err)
	}
}

// firstLine is the first line of a message, for a callback answer, which is
// capped at 200 characters and shows one line on a phone.
func firstLine(text, fallback string) string {
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}

	return fallback
}

// volumeValue is the store's spelling of one volume, for a test and a log.
func volumeValue(volume string) string {
	if !store.ValidVolume(volume) {
		return fmt.Sprintf("not a volume: %q", volume)
	}

	return volume
}
