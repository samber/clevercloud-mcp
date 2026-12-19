package mask

import (
	"slices"
	"strings"
	"testing"
)

// digitsPasswordURLs are credential URLs whose password is only digits: the
// text before the `@` looks like a port, but is userinfo.
var digitsPasswordURLs = []struct{ url, password string }{
	{"redis://user:123456@host:6379", "123456"},
	{"redis://:8675309@redis.internal:6379/0", "8675309"},
	{"amqp://app:20240101@mq.example.com/vhost", "20240101"},
	{"mongodb://u:1234@h1:27017,h2:27017/db", "1234"},
}

func TestEnvValue_MasksCredentialURLWithDigitsPassword(t *testing.T) {
	t.Parallel()

	for _, c := range digitsPasswordURLs {
		if got := EnvValue("FOO", c.url); got != Masked {
			t.Errorf("EnvValue(FOO, %q) = %q, want masked", c.url, got)
		}
	}
}

func TestEmbeddedSecrets_ReturnsDigitsPassword(t *testing.T) {
	t.Parallel()

	for _, c := range digitsPasswordURLs {
		if got := embeddedSecrets(c.url); !slices.Contains(got, c.password) {
			t.Errorf("embeddedSecrets(%q) = %q, want it to hold %q", c.url, got, c.password)
		}
	}

	// The other shapes carry a digits password too: they are no port.
	for _, c := range []struct{ value, password string }{
		{"jdbc:postgresql://h/db?user=u&password=987654", "987654"},
		{"app:5551234@tcp(db:3306)/x", "5551234"},
	} {
		if got := embeddedSecrets(c.value); !slices.Contains(got, c.password) {
			t.Errorf("embeddedSecrets(%q) = %q, want it to hold %q", c.value, got, c.password)
		}
	}
}

func TestScrubber_RemovesDigitsPasswordOfNotedURL(t *testing.T) {
	t.Parallel()

	for _, c := range digitsPasswordURLs {
		s := NewScrubber()
		s.Note(c.url)

		got := s.Scrub("auth failed with secret " + c.password + " on retry")
		if strings.Contains(got, c.password) {
			t.Errorf("Scrub kept the password of %q: %q", c.url, got)
		}
	}
}

func TestPortPathStillSparesPlainURLs(t *testing.T) {
	t.Parallel()

	for _, v := range []string{
		"http://host:8080/path",
		"http://host:8080",
		"host:6379",
		"http://host:8080/a@b",
		"https://host:8080/path@x",
	} {
		if got := EnvValue("FOO", v); got != v {
			t.Errorf("EnvValue(FOO, %q) = %q, want unchanged", v, got)
		}

		if got := embeddedSecrets(v); len(got) != 0 {
			t.Errorf("embeddedSecrets(%q) = %q, want none", v, got)
		}
	}
}
