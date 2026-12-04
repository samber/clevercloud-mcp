package mask

import (
	"encoding/json"
	"strings"
	"testing"
)

// The common credential names the original eight fragments missed.
func TestEnvValue_MasksExtendedNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"DB_PASS", "SMTP_PASS", "MYSQL_PWD", "PGPASS", "ADMIN_PASSWD", "SSH_PASSPHRASE",
		"GOOGLE_APPLICATION_CREDENTIALS", "BASIC_AUTH", "SESSION_SALT", "SLACK_WEBHOOK",
		"PRIVATE_PEM", "REQUEST_SIGNING", "DB_CONN", "author_email",
	} {
		if got := EnvValue(name, "plain-value"); got != Masked {
			t.Errorf("%s = %q, want masked", name, got)
		}
	}
}

// Harmless names stay visible: no new fragment matches them.
func TestEnvValue_HarmlessNamesStayVisible(t *testing.T) {
	t.Parallel()

	for name, value := range map[string]string{
		"PORT": "8080", "NODE_ENV": "production", "LOG_LEVEL": "debug", "CC_RUN_COMMAND": "npm start",
		"HOST": "example.com", "INSTANCE_NUMBER": "2", "TZ": "Europe/Paris",
	} {
		if got := EnvValue(name, value); got != value {
			t.Errorf("%s = %q, want it shown", name, got)
		}
	}
}

// Credential shapes under a neutral name are masked by their value.
func TestEnvValue_MasksExtendedValueShapes(t *testing.T) {
	t.Parallel()

	for name, value := range map[string]string{ //nolint:gosec // G101: fake credentials the test asserts are masked.
		"raw slash in password": "postgres://u:p/ss@host/db",
		"space in password":     "amqp://u:pass word@h",
		"mysql dsn":             "user:pass@tcp(host:3306)/db",
		"mysql unix dsn":        "user:pass@unix(/tmp/sock)/db",
		"jdbc password":         "jdbc:postgresql://h/db?user=u&password=p",
		"libpq keywords":        "host=h user=u password=p",
		"pwd query":             "server=h;uid=u;pwd=p",
		"token kv":              "token=abc123",
		"pem":                   "-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----",
		"jwt":                   "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl",
		"jwt inside other text": "Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig",
		"secret kv upper":       "SECRET=abc",
		"passwd kv":             "passwd=abc",
	} {
		if got := EnvValue("NEUTRAL", value); got != Masked {
			t.Errorf("%s: %q shown, want masked", name, value)
		}
	}

	for _, value := range []string{"https://example.com/path", "https://user@host/", "8080", "true", "a=b"} {
		if got := EnvValue("NEUTRAL", value); got != value {
			t.Errorf("%q masked, want it shown", value)
		}
	}
}

// The password of a noted credential URL is scrubbed on its own too: an app
// often logs it apart from the URL.
func TestScrubber_CredentialURLPasswordAlone(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	s.NoteAll([]string{"postgres://app:S3cretPw%21@host/db"})

	for _, line := range []string{
		"auth failed for user app password S3cretPw!",
		"host=h password=S3cretPw%21",
	} {
		if got := s.Scrub(line); strings.Contains(got, "S3cretPw") {
			t.Errorf("Scrub(%q) = %q, password left", line, got)
		}
	}
}

// Non-nested overlapping values: replacing one after the other would leave
// the tail of the second; every occurrence is located on the original line
// and their union masked, so neither value survives in part.
func TestScrubber_OverlappingValuesBothRemoved(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	s.NoteAll([]string{"AAAABBBB", "BBBBCCCC"})

	got := s.Scrub("xAAAABBBBCCCCx")
	for _, part := range []string{"AAAA", "BBBB", "CCCC"} {
		if strings.Contains(got, part) {
			t.Fatalf("Scrub = %q, %s left", got, part)
		}
	}

	if got != "x"+Masked+"x" {
		t.Fatalf("Scrub = %q, want one mask for the joined run", got)
	}
}

// A JSON encoder with HTML escaping off writes <, > and & raw: that form is
// scrubbed too.
func TestScrubber_JSONWithoutHTMLEscaping(t *testing.T) {
	t.Parallel()

	const secret = `p<a>&"q`

	s := NewScrubber()
	s.NoteAll([]string{secret})

	var b strings.Builder

	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(map[string]string{"v": secret}); err != nil {
		t.Fatal(err)
	}

	if got := s.Scrub(b.String()); strings.Contains(got, `p<a>&\"q`) {
		t.Fatalf("Scrub = %q", got)
	}
}

// NoteAll registers like Note, value by value.
func TestScrubber_NoteAllMatchesNote(t *testing.T) {
	t.Parallel()

	values := []string{"first-secret", "second\nmulti-line-secret", "x", ""}

	one, all := NewScrubber(), NewScrubber()
	for _, v := range values {
		one.Note(v)
	}

	all.NoteAll(values)

	line := "first-secret second multi-line-secret"
	if a, b := one.Scrub(line), all.Scrub(line); a != b {
		t.Fatalf("Note gives %q, NoteAll gives %q", a, b)
	}
}

// A value overlapping itself (xyxy in xyxyxy) is covered on every occurrence,
// so no part of a second, overlapping occurrence is left.
func TestScrubber_SelfOverlappingOccurrences(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	s.NoteAll([]string{"xyxy"})

	if got := s.Scrub("-xyxyxy-"); got != "-"+Masked+"-" {
		t.Fatalf("Scrub = %q", got)
	}
}
