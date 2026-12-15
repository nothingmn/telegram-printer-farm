package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The defaults this code holds when the host sends nothing. Each is the default
// module.yaml publishes for the same key: what the manifest tells an operator the
// module does when they write nothing, and what it does. A test holds the two
// together by reading module.yaml.
const (
	defaultFarmName  = "Printer farm"
	defaultReadEvery = "15s"
	defaultAdminID   = ""
)

// The bounds on read_every. The floor is the bus's own coalescing window plus a
// margin, and the ceiling is the point at which a printer going quiet is noticed
// later than the 30 s staleness horizon this module reports in.
const (
	minReadEvery = 2 * time.Second
	maxReadEvery = 5 * time.Minute
)

// maxFarmName is as much of a name as a Telegram message line can carry before it
// stops being a name. The board is plain text, so this is a courtesy rather than a
// protocol limit.
const maxFarmName = 64

// botTokenShape is what @BotFather prints, and the only shape this module accepts: the bot's numeric
// id, a colon, then a secret of letters, digits, underscores and hyphens. A token of any other shape
// can carry a character the URL machinery escapes, and an escaped token in an error line is a token in
// a log.
var botTokenShape = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)

// Settings is what an operator writes under this instance's config block. The host
// merges it over the defaults module.yaml declares and sends the result on
// plugin.configure. A key this struct does not carry refuses the start, so a typo
// is found before a request is.
//
// There are four settings and no more. Who may talk to the bot, where each chat's
// board lives, the getUpdates offset and the bus cursor are not settings: they
// change while the module runs, and a settings save is a restart — which is a
// terrible answer to a button press. Those live in the module's own store.
//
// ReadEvery is text because module.yaml declares it as a `duration`, and a duration
// reaches this process as the operator's own words — "15s", "90s", "2m". Parsing it
// here is what lets a bad value be refused by name instead of silently becoming a
// zero interval. AdminUserID is text for the same reason: a numeric option would
// arrive as a number this struct could not tell from a default of zero, and zero
// is "no admin named", which is a state worth distinguishing.
type Settings struct {
	// BotToken is the token @BotFather gave the bot. It travels in the request
	// path of every Telegram call, so it is never logged and never written to the
	// module's own store.
	BotToken string `json:"bot_token"`

	// AdminUserID is the numeric Telegram user id of the first admin, which the
	// operator reads from @userinfobot. It is written into the allowlist once, at
	// the first start; from then on the store is where the list lives, and this
	// setting is a migration source rather than an editor.
	AdminUserID string `json:"admin_user_id"`

	// FarmName is what the bot calls this farm in its answers.
	FarmName string `json:"farm_name"`

	// ReadEvery is how often the printer list is read.
	ReadEvery string `json:"read_every"`
}

// withDefaults trims what a person typed and fills in what they left out.
func (s Settings) withDefaults() Settings {
	s.BotToken = strings.TrimSpace(s.BotToken)
	s.AdminUserID = strings.TrimSpace(s.AdminUserID)
	s.FarmName = strings.TrimSpace(s.FarmName)

	if s.FarmName == "" {
		s.FarmName = defaultFarmName
	}

	if strings.TrimSpace(s.ReadEvery) == "" {
		s.ReadEvery = defaultReadEvery
	}

	return s
}

// check refuses settings this module cannot run on, naming the key and the value.
//
// A refusal here stops the start rather than running on a default the operator did
// not choose: a read_every of "15" is a typo, and reading the printer list every
// fifteen nanoseconds while the log says nothing is the failure a silent default
// would buy.
func (s Settings) check() error {
	if len(s.FarmName) > maxFarmName {
		return fmt.Errorf("the setting farm_name is %d characters and the limit is %d",
			len(s.FarmName), maxFarmName)
	}

	if _, err := s.readEvery(); err != nil {
		return err
	}

	if _, err := s.admin(); err != nil {
		return err
	}

	if strings.ContainsAny(s.BotToken, " \t\r\n") {
		return fmt.Errorf("the setting bot_token has white space in it; paste the token on its own, as @BotFather printed it")
	}

	// A BotFather token is the bot's numeric id, a colon, and a secret of letters, digits,
	// underscores and hyphens. Anything else is a bot name, a URL, a half-copied line — or a token
	// carrying a quote, an angle bracket or a percent sign, which the URL machinery escapes before it
	// reaches an error line, where no exact-string scrubbing can find it. This module will not hold a
	// token it cannot keep out of a log, so a value of any other shape is refused here, at the start,
	// rather than at the first poll.
	if s.BotToken != "" && !botTokenShape.MatchString(s.BotToken) {
		return fmt.Errorf("the setting bot_token is not the shape @BotFather prints: digits, a colon, then letters, digits, underscores or hyphens. " +
			"A token with a quote, an angle bracket or a percent sign cannot be sent to Telegram, and this module will not hold one it cannot keep out of an error line")
	}

	return nil
}

// readEvery parses read_every and holds it to its bounds.
func (s Settings) readEvery() (time.Duration, error) {
	parsed, err := time.ParseDuration(s.ReadEvery)
	if err != nil {
		return 0, fmt.Errorf("the setting read_every is %q, and time.ParseDuration cannot read it: %w", s.ReadEvery, err)
	}

	if parsed < minReadEvery || parsed > maxReadEvery {
		return 0, fmt.Errorf("the setting read_every is %s, and this module reads the fleet from %s to %s",
			parsed, minReadEvery, maxReadEvery)
	}

	return parsed, nil
}

// admin parses admin_user_id, and answers zero for one nobody set.
//
// Zero is a supported state and a loud one: a module with no admin can run, serve
// its routes and answer a person it was told about, and nobody can be let in
// through the bot. The start logs that once, in words, because a bot whose door
// has nobody behind it looks exactly like a bot that is broken.
func (s Settings) admin() (int64, error) {
	if s.AdminUserID == "" {
		return 0, nil
	}

	id, err := strconv.ParseInt(s.AdminUserID, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("the setting admin_user_id is %q, and a Telegram user id is a number such as 123456789: %w",
			s.AdminUserID, err)
	}

	if id <= 0 {
		return 0, fmt.Errorf("the setting admin_user_id is %d, and a Telegram user id is a positive number", id)
	}

	return id, nil
}

// botOn reports whether a token is set, which is the whole of whether the Telegram
// half runs. A module with no token is a supported install: its routes answer and
// its log says the bot is off.
func (s Settings) botOn() bool { return s.BotToken != "" }
