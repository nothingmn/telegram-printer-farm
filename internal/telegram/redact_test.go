package telegram

import (
	"context"
	"strings"
	"testing"
)

// TestRedactRemovesEveryShapeTheTokenArrivesIn is the mechanism behind Prusa's first finding. A token
// was replaced as typed; Go escapes a URL before it prints one, so a token with a quote, an angle
// bracket or a stray percent sign survived into the status route's last_error and the log.
func TestRedactRemovesEveryShapeTheTokenArrivesIn(t *testing.T) {
	for _, token := range []string{`123:"abc`, "123:<abc>", "123:ab%c"} {
		client := &Client{token: token}

		shapes := []string{
			// What the transport prints: the address, escaped.
			`Post "https://api.telegram.org/bot` + token + `/getUpdates": dial tcp: refused`,
			"https://api.telegram.org/bot" + urlEscape(token) + "/getUpdates",
			// And the bare segment, which is all that is left once the URL has been cut about.
			"see /bot" + token + " and nothing else",
		}

		for _, held := range shapes {
			said := client.redact(held)

			if strings.Contains(said, token) {
				t.Fatalf("the token survived as typed: %q became %q", held, said)
			}

			if strings.Contains(said, urlEscape(token)) && urlEscape(token) != token {
				t.Fatalf("the token survived escaped: %q became %q", held, said)
			}

			if !strings.Contains(said, redacted) {
				t.Fatalf("nothing was put in place of the token: %q became %q", held, said)
			}
		}
	}
}

// TestAnAddressThatCannotBeParsedCarriesNoToken is the exact path Prusa named: a token with a stray
// percent sign makes the address unparseable, and url.Parse's error prints that address — which the
// check on the declared space then handed back as it came.
func TestAnAddressThatCannotBeParsedCarriesNoToken(t *testing.T) {
	const token = "123:ab%c"

	client := New(token, Options{})

	err := client.once(context.Background(), "https://api.telegram.org/bot"+token+"/getUpdates", "getUpdates", nil, nil)
	if err == nil {
		t.Fatal("an address that is not a URL was allowed")
	}

	said := err.Error()

	if strings.Contains(said, token) || strings.Contains(said, urlEscape(token)) {
		t.Fatalf("the refusal carries the token: %q", said)
	}

	if !strings.Contains(said, redacted) {
		t.Fatalf("the refusal does not say a token was removed: %q", said)
	}
}

// urlEscape is the shape Go puts the token in when it escapes an address, without importing net/url
// twice under different names in one package's tests.
func urlEscape(text string) string {
	escaped := strings.NewReplacer(`"`, "%22", "<", "%3C", ">", "%3E", "%", "%25").Replace(text)

	return escaped
}
