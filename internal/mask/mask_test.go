package mask

import (
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEnvValue_MasksSecretNames(t *testing.T) {
	t.Parallel()

	names := []string{
		"db_password", "API_TOKEN", "MY_KEY_ID", "ENCRYPTION_KEY", "DATABASE_URL",
		"REDIS_URI", "SENTRY_DSN", "TLS_CERT", "client_secret",
		"PASSWORD", "password", "PassWord", "SECRET", "secret", "Secret",
		"TOKEN", "token", "Token", "KEY", "key", "Key", "URI", "uri", "Uri",
		"URL", "url", "Url", "DSN", "dsn", "Dsn", "CERT", "cert", "Cert",
		"PASSWORD_HASH", "SECRET_SAUCE", "TOKEN_TTL", "KEY_ID", "URI_BASE", "URL_PUBLIC",
		"DSN_MAIN", "CERT_PATH", "APP_PASSWORD_X", "x_secret_y", "a_token_b", "a_key_b",
		"a_uri_b", "a_url_b", "a_dsn_b", "a_cert_b", "monKeyboard",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := EnvValue(name, "plain"); got != Masked {
				t.Fatalf("EnvValue(%q) = %q, want %q", name, got, Masked)
			}
		})
	}
}

func TestEnvValue_KeepsPlainNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"PORT", "NODE_ENV", "LOG_LEVEL", "REGION", ""} {
		if got := EnvValue(name, "plain"); got != "plain" {
			t.Errorf("EnvValue(%q) = %q, want plain", name, got)
		}
	}
}

func TestEnvValue_MasksCredentialURLs(t *testing.T) {
	t.Parallel()

	masked := []string{
		"postgres://u:p@h/db",
		"scheme://:pass@host",
		"a+b-c.d1://u:p@h",
		"postgres://u:p@[::1]:5432/db",
		"postgres://u:p%40ss@host/db",
		"postgres://u:p%2Fss%3A@host/db?sslmode=require&x=1",
		`{"dsn":"mysql://root:hunter2@db:3306/app","other":1}`,
		`psql "postgres://u:p@h/db" -c 'select 1'`,
		"see https://admin:s3cret@example.com/x for details",
		"https://u:p@h/?a=b@c",
		"amqps://guest:guest@rabbit.example.com:5671/vhost",
		strings.Repeat("x", 100000) + "redis://:pw@h:6379" + strings.Repeat("y", 100000),
	}
	for _, v := range masked {
		if got := EnvValue("FOO", v); got != Masked {
			t.Errorf("EnvValue(FOO, %.60q) = %.60q, want masked", v, got)
		}
	}

	kept := []string{
		"https://example.com/x",
		"https://user@host/",
		"https://user@host:8080/path",
		"https://host:8080/path@x",
		"https://example.com/x?email=a:b@c",
		"plain text with user:pass@host but no scheme",
		"://u:p@h",
		"https://u:@h/",
		"",
	}
	for _, v := range kept {
		got := EnvValue("FOO", v)
		if got != v {
			t.Errorf("EnvValue(FOO, %q) = %q, want unchanged", v, got)
		}
	}
}

func TestEnvValue_CredentialURLLargeInputIsFast(t *testing.T) {
	t.Parallel()

	inputs := []string{
		strings.Repeat("a://", 250000),
		"a://" + strings.Repeat(":", 1<<20),
		"a://" + strings.Repeat("u:", 500000),
		strings.Repeat("a", 1<<20),
	}
	start := time.Now()

	for _, in := range inputs {
		_ = EnvValue("FOO", in)
	}

	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("credential URL scan took %v", elapsed)
	}
}

func TestEnvValue_EmptyValueIsNeverMasked(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"", "PASSWORD", "api_token", "FOO", "DATABASE_URL"} {
		if got := EnvValue(name, ""); got != "" {
			t.Errorf("EnvValue(%q, \"\") = %q, want empty", name, got)
		}
	}
}

func TestAddonValue_AlwaysMasked(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, value string }{
		{"POSTGRESQL_ADDON_HOST", "h"}, {"PORT", "5432"}, {"", "x"}, {"FOO", " "},
	} {
		if got := AddonValue(tc.name, tc.value); got != Masked {
			t.Errorf("AddonValue(%q, %q) = %q", tc.name, tc.value, got)
		}
	}

	if got := AddonValue("PASSWORD", ""); got != "" {
		t.Errorf("empty add-on value = %q, want empty", got)
	}
}

func TestScrubber_RemovesNotedValueFromLine(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	s.Note("hunter2-secret")
	got := s.Scrub("login ok password=hunter2-secret again hunter2-secret")

	want := "login ok password=[masked] again [masked]"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	if got := s.Scrub("nothing here"); got != "nothing here" {
		t.Fatalf("unrelated line changed: %q", got)
	}
}

func TestScrubber_IgnoresShortValues(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	for _, v := range []string{"1", "on", "abc", "", "    ", "\t\n", "  "} {
		s.Note(v)
	}

	line := "port 1 is on abc 123"
	if got := s.Scrub(line); got != line {
		t.Fatalf("short or blank values scrubbed: %q", got)
	}

	s.Note("abcd")

	if got := s.Scrub("xabcdx"); got != "x[masked]x" {
		t.Fatalf("4-byte value not scrubbed: %q", got)
	}
	// Multibyte: 2 runes but 6 bytes, long enough by the byte rule.
	s.Note("日本")

	if got := s.Scrub("a日本b"); got != "a[masked]b" {
		t.Fatalf("multibyte value not scrubbed: %q", got)
	}
}

func TestScrubber_OverlappingValuesLongestFirst(t *testing.T) {
	t.Parallel()
	// Noted shorter first, so only a longest-first sort removes the whole secret.
	s := NewScrubber()
	s.Note("pass")
	s.Note("password123")

	if got := s.Scrub("x password123 y"); got != "x [masked] y" {
		t.Fatalf("got %q, want whole value removed", got)
	}

	s2 := NewScrubber()
	s2.Note("password123")
	s2.Note("pass")

	if got := s2.Scrub("x password123 y pass"); got != "x [masked] y [masked]" {
		t.Fatalf("got %q", got)
	}
}

func TestScrubber_RemovesEncodedVariants(t *testing.T) {
	t.Parallel()

	sensitive := `p&"\ w€é日`
	s := NewScrubber()
	s.Note(sensitive)

	jsonBytes, err := json.Marshal(sensitive)
	if err != nil {
		t.Fatal(err)
	}

	jsonForm := string(jsonBytes[1 : len(jsonBytes)-1])

	forms := map[string]string{
		"raw":   sensitive,
		"query": url.QueryEscape(sensitive),
		"path":  url.PathEscape(sensitive),
		"json":  jsonForm,
	}
	for name, form := range forms {
		line := "before " + form + " after"

		got := s.Scrub(line)
		if got != "before [masked] after" {
			t.Errorf("%s form: got %q", name, got)
		}

		if strings.Contains(got, form) {
			t.Errorf("%s form survived", name)
		}
	}
	// A JSON log line embedding the value.
	line := `{"msg":"` + jsonForm + `"}`
	if got := s.Scrub(line); strings.Contains(got, jsonForm) {
		t.Errorf("json line not scrubbed: %q", got)
	}
}

func TestScrubber_NilReceiverIsSafe(t *testing.T) {
	t.Parallel()

	var s *Scrubber
	s.Note("something long")

	if got := s.Scrub("keep me"); got != "keep me" {
		t.Fatalf("got %q", got)
	}

	if s.Overflowed() {
		t.Fatal("nil scrubber reports overflow")
	}
}

func TestScrubber_ConcurrentUse(t *testing.T) {
	t.Parallel()

	s := NewScrubber()

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()

			for j := range 200 {
				s.Note("secret-value-" + itoa(i) + strings.Repeat("x", j%5))
			}
		}(i)
		go func() {
			defer wg.Done()

			for range 200 {
				_ = s.Scrub("line with secret-value-0 and more")
				_ = s.Overflowed()
			}
		}()
	}

	wg.Wait()

	if got := s.Scrub("secret-value-0"); got != Masked {
		t.Fatalf("got %q", got)
	}
}

func TestScrubber_OverflowFailsClosed(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	if s.Overflowed() {
		t.Fatal("fresh scrubber overflowed")
	}

	for i := range maxScrubValues + 10 {
		s.Note("value-" + strings.Repeat("z", 3) + "-" + itoa(i))
	}

	if !s.Overflowed() {
		t.Fatal("expected overflow after exceeding maxScrubValues")
	}
	// Overflow must not corrupt what was already registered.
	if got := s.Scrub("value-zzz-0"); got != Masked {
		t.Fatalf("first value no longer scrubbed: %q", got)
	}
}

func TestScrubber_LargeInputIsFast(t *testing.T) {
	t.Parallel()

	s := NewScrubber()

	var sb strings.Builder

	for i := range 200 {
		v := "secret-" + itoa(i) + "-value"
		s.Note(v)
		sb.WriteString(v)
		sb.WriteString(" ")
	}

	chunk := sb.String()
	line := strings.Repeat("lorem ipsum dolor sit amet ", 40000)[:1<<20-len(chunk)] + chunk
	start := time.Now()
	got := s.Scrub(line)

	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("scrub took %v", elapsed)
	}

	if strings.Contains(got, "secret-") {
		t.Fatal("secret survived in large line")
	}
}

func itoa(i int) string {
	b, err := json.Marshal(i)
	if err != nil {
		panic(err)
	}

	return string(b)
}

func TestScrubber_TrailingNewlineValueIsScrubbedFromBareLine(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	s.Note("hunter2pw\n")

	if got := s.Scrub("connecting with hunter2pw"); got != "connecting with [masked]" {
		t.Fatalf("got %q", got)
	}

	padded := NewScrubber()
	padded.Note("  hunter2pw\t ")

	if got := padded.Scrub("pw=hunter2pw."); got != "pw=[masked]." {
		t.Fatalf("padded: got %q", got)
	}

	s2 := NewScrubber()
	s2.Note("  \thunter2pw \n ")

	if got := s2.Scrub("pw=hunter2pw."); got != "pw=[masked]." {
		t.Fatalf("got %q", got)
	}
}

func TestScrubber_MultiLineValueIsScrubbedLineByLine(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	s.Note("-----BEGIN KEY-----\nMIIEsecretline1\nMIIEsecretline2\n-----END KEY-----")

	for _, line := range []string{"MIIEsecretline1", "MIIEsecretline2"} {
		if got := s.Scrub("log: " + line); got != "log: [masked]" {
			t.Errorf("line %q: got %q", line, got)
		}
	}
	// The whole value still matches when it appears intact.
	if got := s.Scrub("x -----BEGIN KEY-----\nMIIEsecretline1\nMIIEsecretline2\n-----END KEY----- y"); got != "x [masked] y" {
		t.Errorf("whole value: got %q", got)
	}
}

func TestScrubber_CRLFValue(t *testing.T) {
	t.Parallel()

	for name, value := range map[string]string{
		"crlf": "firstsecret1\r\nsecondsecret2\r\n",
		"cr":   "firstsecret1\rsecondsecret2\r",
	} {
		s := NewScrubber()
		s.Note(value)

		if got := s.Scrub("a firstsecret1 b"); got != "a [masked] b" {
			t.Errorf("%s first: got %q", name, got)
		}

		if got := s.Scrub("a secondsecret2 b"); got != "a [masked] b" {
			t.Errorf("%s second: got %q", name, got)
		}
	}
}

func TestScrubber_ShortLinesOfMultiLineValueAreIgnored(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	s.Note("abc\nlongenoughline\n  on  \n")

	line := "abc on longenoughline"
	if got := s.Scrub(line); got != "abc on [masked]" {
		t.Fatalf("got %q", got)
	}
}

func TestScrubber_TooManyLinesSetsOverflow(t *testing.T) {
	t.Parallel()

	var sb strings.Builder
	for i := range maxLinesPerValue + 5 {
		sb.WriteString("line-number-" + itoa(i) + "\n")
	}

	s := NewScrubber()
	s.Note(sb.String())

	if !s.Overflowed() {
		t.Fatal("expected overflow for too many lines")
	}
	// The first lines are still registered.
	if got := s.Scrub("line-number-0"); got != Masked {
		t.Fatalf("first line not scrubbed: %q", got)
	}

	ok := NewScrubber()
	ok.Note(strings.Repeat("line-number-x\n", maxLinesPerValue))

	if ok.Overflowed() {
		t.Fatal("exactly maxLinesPerValue lines must not overflow")
	}
}

func TestScrubber_WhitespaceOnlyValueStillIgnored(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	s.Note("      \n\t\r\n   ")

	line := "a   b\n c"
	if got := s.Scrub(line); got != line {
		t.Fatalf("got %q", got)
	}

	if s.Overflowed() {
		t.Fatal("unexpected overflow")
	}
}
