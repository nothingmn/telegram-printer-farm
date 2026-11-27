package telegram

import (
	"strconv"
	"strings"
)

// MaxText is the longest text one Telegram message carries, in characters. The
// board is trimmed to it rather than refused, because a farm of fifty printers
// is a real farm and the message is a board rather than a document.
const MaxText = 4096

// Update is one thing that happened to the bot: a message somebody sent, or a
// button somebody pressed.
//
// Only the two members this module handles are carried. Telegram sends others —
// an edit, a join, a poll — and a member this struct does not carry is dropped
// by the decoder, which is the right answer for a bot whose command menu is a
// decision not yet taken: an unknown update costs nothing and is not an error.
type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

// Message is one message in one chat.
type Message struct {
	MessageID int64  `json:"message_id"`
	From      *User  `json:"from,omitempty"`
	Chat      Chat   `json:"chat"`
	Date      int64  `json:"date,omitempty"`
	Text      string `json:"text,omitempty"`
}

// Chat is where a message was sent. The id is the number this module's allowlist
// holds: it is stable for a person, and a group's is stable for the group.
type Chat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type,omitempty"`
	Title     string `json:"title,omitempty"`
	Username  string `json:"username,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
}

// Name is the most human word Telegram gave this chat, for a log line and a
// list. It is never empty.
func (c Chat) Name() string {
	for _, held := range []string{c.Title, c.Username, c.FirstName} {
		if strings.TrimSpace(held) != "" {
			return held
		}
	}

	return strconv.FormatInt(c.ID, 10)
}

// User is who sent a message. The names are what Telegram calls the person now,
// which is not the same thing as what this module's store holds: a person renames
// themselves and every update after that carries the new words.
type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
	Username  string `json:"username,omitempty"`
}

// CallbackQuery is a press on an inline keyboard button.
type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data,omitempty"`
}

// InlineKeyboardMarkup is the keyboard that travels under a message. Support for
// it is here because the command menu will use it; this release draws none.
type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

// InlineKeyboardButton is one key. Exactly one of CallbackData and URL is set.
type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

// BotCommand is one entry of the menu Telegram shows when somebody types a slash.
type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// GetUpdatesParams is one long poll.
//
// Offset is the update id Telegram should start after: it confirms every update
// below it, which is why the offset is written to the store only after an update
// has been handled and never before.
type GetUpdatesParams struct {
	Offset         int64    `json:"offset,omitempty"`
	Timeout        int      `json:"timeout,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	AllowedUpdates []string `json:"allowed_updates,omitempty"`
}

// SendMessageParams is one message posted into one chat.
type SendMessageParams struct {
	ChatID              int64                 `json:"chat_id"`
	Text                string                `json:"text"`
	ReplyMarkup         *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
	DisableNotification bool                  `json:"disable_notification,omitempty"`
}

// EditMessageTextParams replaces the text of a message this bot sent.
//
// It is how a farm board stays one message: /status edits the message the chat
// already holds rather than posting another one every time somebody asks.
type EditMessageTextParams struct {
	ChatID      int64                 `json:"chat_id"`
	MessageID   int64                 `json:"message_id"`
	Text        string                `json:"text"`
	ReplyMarkup *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
}

// AnswerCallbackQueryParams answers a button press, so the client stops showing
// it as pending. Telegram requires it within a few seconds of the press.
type AnswerCallbackQueryParams struct {
	CallbackQueryID string `json:"callback_query_id"`
	Text            string `json:"text,omitempty"`
	ShowAlert       bool   `json:"show_alert,omitempty"`
}
