package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nothingmn/telegram-printer-farm/internal/telegram"
)

// Registry is every command this bot answers, in the order it was registered.
//
// It is a closed table read on the poll goroutine and on nothing else, so it is
// not guarded: a handler is added at start-up, before the poll runs, and never
// afterwards. A menu that could change while the bot is talking would need a lock
// and would still have to answer "which menu was that message read against"; that
// is a decision for the release that makes the menu editable, not this one.
type Registry struct {
	order []string
	by    map[string]Command
}

// Command is one thing the bot answers.
type Command struct {
	// Name is what follows the slash, without it: "status". It is lower-case
	// letters, digits and underscores, which is what Telegram accepts in a menu.
	Name string
	// Usage is the one line /help prints, such as "/status — the farm board".
	Usage string
	// Summary is what Telegram's own menu prints beside the command. Telegram
	// allows at most 256 characters and shows about a third of that.
	Summary string
	// Menu reports whether this command belongs in Telegram's menu. A command
	// that only makes sense after a button press does not.
	Menu bool
	// Run is the handler. It runs on the poll goroutine and must not block on a
	// network call: a handler that waited would hold up the next update, and the
	// queue is where sending belongs.
	Run func(ctx context.Context, chat *Chat) error
}

// The refusals a registration can meet. They are found at start-up.
var (
	// ErrDuplicateCommand reports a name already registered.
	ErrDuplicateCommand = errors.New("bot: that command is already registered")
	// ErrBadCommand reports a name Telegram would not accept, or a command with
	// no handler.
	ErrBadCommand = errors.New("bot: that is not a command")
)

// Add registers one command.
func (r *Registry) Add(command Command) error {
	if r.by == nil {
		r.by = map[string]Command{}
	}

	if !validName(command.Name) {
		return fmt.Errorf("%w: the name %q is not lower-case letters, digits and underscores, 1 to 32 of them",
			ErrBadCommand, command.Name)
	}

	if command.Run == nil {
		return fmt.Errorf("%w: %q has no handler", ErrBadCommand, command.Name)
	}

	if strings.TrimSpace(command.Usage) == "" {
		return fmt.Errorf("%w: %q has no usage line", ErrBadCommand, command.Name)
	}

	if _, held := r.by[command.Name]; held {
		return fmt.Errorf("%w: %q", ErrDuplicateCommand, command.Name)
	}

	r.by[command.Name] = command
	r.order = append(r.order, command.Name)

	return nil
}

// Lookup answers the command with that name.
func (r *Registry) Lookup(name string) (Command, bool) {
	command, ok := r.by[name]

	return command, ok
}

// List is every command, in the order it was registered.
func (r *Registry) List() []Command {
	out := make([]Command, 0, len(r.order))

	for _, name := range r.order {
		out = append(out, r.by[name])
	}

	return out
}

// Menu is what Telegram shows when somebody types a slash: the commands that
// asked for it, in registration order.
func (r *Registry) Menu() []telegram.BotCommand {
	out := make([]telegram.BotCommand, 0, len(r.order))

	for _, name := range r.order {
		command := r.by[name]
		if !command.Menu {
			continue
		}

		out = append(out, telegram.BotCommand{Command: command.Name, Description: command.Summary})
	}

	return out
}

// validName reports whether a name is one Telegram accepts for a command.
func validName(name string) bool {
	if name == "" || len(name) > 32 {
		return false
	}

	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_':
		default:
			return false
		}
	}

	return true
}
