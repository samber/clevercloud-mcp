package mask

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Masked replaces every value this package hides.
const Masked = "[masked]"

// secretNameFragments is the list of the design spec ("Secrets" section): an
// env var whose name contains one of these, in any case, is masked. The owner
// extended the spec's first eight with the common credential names they
// missed: PASS covers PASSWD, PASSPHRASE and DB_PASS, CRED covers
// CREDENTIALS. Substring matching over-masks a few harmless names (AUTH in
// AUTHOR, SIGN in DESIGN): accepted, masking is the safe direction.
var secretNameFragments = []string{
	"PASSWORD", "SECRET", "TOKEN", "KEY", "URI", "URL", "DSN", "CERT",
	"PASS", "PWD", "CRED", "AUTH", "PRIVATE", "SALT", "SIGN", "WEBHOOK", "CONN",
}

// credentialURL matches `scheme://user:password@`: a scheme of letters, digits,
// `+`, `-` and `.` starting with a letter, a user without whitespace, `:`, `/`
// or `@`, a colon, and a non-empty password running to the next `@` on the
// line (raw `/` and spaces included: a password is often not URL-encoded).
// `https://user@host/` (no password) and `https://host/x?a=b:c@d` (a `/` before
// the colon) do not match. The password is submatch 1. Go's regexp engine runs
// in linear time, so large inputs cannot cause backtracking.
var credentialURL = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.\-]*://[^\s:/@]*:([^@\r\n]+)@`)

// secretValueShapes match credentials by their shape, whatever the variable's
// name: a scheme-less Go MySQL DSN (`user:pass@tcp(host)/db`, password in
// submatch 1), a password, secret or token key in a JDBC query, libpq or
// key=value connection string (value in submatch 1), a PEM block, and a JWT.
// Each shape runs only on a value holding one of its hints (a plain substring
// test), so a large value pays at most the regexps it could match.
var secretValueShapes = []valueShape{
	{hints: []string{"@tcp(", "@tcp6(", "@unix("}, re: regexp.MustCompile(`[^\s:/@]+:([^\s@]+)@(?:tcp6?|unix)\(`)},
	{hints: []string{"="}, re: regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:password|passwd|pwd|secret|token)=([^\s&;]+)`)},
	{hints: []string{"-----BEGIN "}},
	{hints: []string{"eyJ"}, re: regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+`)},
}

// valueShape is a credential shape: a value matches when it holds one of the
// hints and, when re is set, re matches too.
type valueShape struct {
	hints []string
	re    *regexp.Regexp
}

func (v valueShape) hinted(value string) bool {
	for _, h := range v.hints {
		if strings.Contains(value, h) {
			return true
		}
	}

	return false
}

func (v valueShape) matches(value string) bool {
	return v.hinted(value) && (v.re == nil || v.re.MatchString(value))
}

// portPath recognises a credentialURL "password" that is a port followed by a
// path (https://host:8080/path@x): a plain URL, not a credential. The `/` is
// required: the group runs to the `@`, so digits alone (redis://u:123456@h)
// are a password, not a port.
var portPath = regexp.MustCompile(`^[0-9]+/`)

// mayHoldCredentialURL is the substring pre-test of credentialURL: a scheme
// separator and the `@` ending the password.
func mayHoldCredentialURL(value string) bool {
	return strings.Contains(value, "://") && strings.Contains(value, "@")
}

// hasCredentialURL reports a credential URL in value, ignoring host:port/path
// matches.
func hasCredentialURL(value string) bool {
	// The password runs to an `@`, so a value without one cannot match.
	// MatchString then rejects most values without tracking submatches, which
	// the search below must do and which costs several times more.
	if !mayHoldCredentialURL(value) || !credentialURL.MatchString(value) {
		return false
	}

	for _, m := range credentialURL.FindAllStringSubmatch(value, -1) {
		if !portPath.MatchString(m[1]) {
			return true
		}
	}

	return false
}

const (
	// maxInspectLen is the largest value (in bytes) the shape regexps run on.
	// Values are otherwise bounded only by the 8 MiB response cap, where the
	// regexps cost over a second of CPU per value; a real env value is far
	// shorter, so a larger one is masked without inspection.
	maxInspectLen = 16 << 10

	// minScrubLen is the shortest value (in bytes) a Scrubber records. A 1-3
	// byte value such as "1" or "on" would blank unrelated text in every log
	// line, making the logs useless while hiding almost nothing.
	minScrubLen = 4

	// maxScrubValues caps the registered variants, so a call that reads
	// thousands of env values cannot make Scrub arbitrarily slow
	// (O(len(line) * variants)). Beyond it Note ignores new values and
	// Overflowed reports true.
	maxScrubValues = 4096

	// maxLinesPerValue caps the lines registered from one multi-line value, so
	// a huge pasted blob cannot grow the variant list by itself. A value with
	// more lines registers its first maxLinesPerValue and sets Overflowed.
	// 64 covers a 4096-bit RSA PEM key (about 55 lines).
	maxLinesPerValue = 64
)

// EnvValue returns value, or Masked when name or value looks secret, or when
// value is longer than maxInspectLen bytes. An empty value is returned as is:
// there is nothing to hide.
func EnvValue(name, value string) string {
	if value == "" {
		return value
	}

	if len(value) > maxInspectLen {
		return Masked
	}

	upper := strings.ToUpper(name)
	for _, fragment := range secretNameFragments {
		if strings.Contains(upper, fragment) {
			return Masked
		}
	}

	if hasCredentialURL(value) {
		return Masked
	}

	for _, shape := range secretValueShapes {
		if shape.matches(value) {
			return Masked
		}
	}

	return value
}

// embeddedSecrets returns the passwords a value carries inside a credential
// URL, a DSN or a key=value string, raw and URL-unescaped: an application
// often logs the password apart from the string that holds it. A value longer
// than maxInspectLen bytes returns none: the regexps never run on it.
func embeddedSecrets(value string) []string {
	if len(value) > maxInspectLen {
		return nil
	}

	var out []string

	shapes := []valueShape{{hints: []string{"://"}, re: credentialURL}, secretValueShapes[0], secretValueShapes[1]}

	for _, shape := range shapes {
		if !shape.hinted(value) || (shape.re == credentialURL && !mayHoldCredentialURL(value)) {
			continue
		}

		for _, m := range shape.re.FindAllStringSubmatch(value, -1) {
			// portPath only tells a URL from a credential URL: the other
			// shapes hold a password whatever its characters.
			if len(m) < 2 || m[1] == "" || (shape.re == credentialURL && portPath.MatchString(m[1])) {
				continue
			}

			out = append(out, m[1])

			if unescaped, err := url.PathUnescape(m[1]); err == nil && unescaped != m[1] {
				out = append(out, unescaped)
			}
		}
	}

	return out
}

// AddonValue returns Masked for any non-empty value: add-on env is
// credentials by design. An empty value is returned as is.
func AddonValue(_, value string) string {
	if value == "" {
		return value
	}

	return Masked
}

// Scrubber removes noted values from text. The zero value is not usable; call
// NewScrubber. A nil *Scrubber is a valid no-op. It is safe for concurrent use.
type Scrubber struct {
	mu         sync.RWMutex
	seen       map[string]struct{}
	variants   []string // sorted longest first
	overflowed bool
}

// NewScrubber returns an empty Scrubber.
func NewScrubber() *Scrubber {
	return &Scrubber{seen: make(map[string]struct{})}
}

// Note records value, and its URL-query-escaped, URL-path-escaped and
// JSON-escaped forms, for removal. Values shorter than minScrubLen bytes and
// blank values are ignored. When recording would pass maxScrubValues variants,
// the value is dropped and Overflowed reports true.
func (s *Scrubber) Note(value string) {
	s.NoteAll([]string{value})
}

// NoteAll records every value like Note, sorting the variant list once for
// the whole batch instead of once per value.
func (s *Scrubber) NoteAll(values []string) {
	if s == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var fresh []string

	for _, value := range values {
		fresh = append(fresh, s.freshFormsLocked(value, len(s.variants)+len(fresh))...)
	}

	if len(fresh) == 0 {
		return
	}

	merged := append(append(make([]string, 0, len(s.variants)+len(fresh)), s.variants...), fresh...)
	sort.SliceStable(merged, func(i, j int) bool { return len(merged[i]) > len(merged[j]) })
	s.variants = merged
}

// freshFormsLocked returns the forms of value not yet recorded, marked as
// seen, or none when they would take the registered count (the list plus the
// batch so far) past maxScrubValues; Overflowed is then set. s.mu is held.
func (s *Scrubber) freshFormsLocked(value string, registered int) []string {
	if !Scrubbable(value) {
		return nil
	}

	sources, tooManyLines := sourcesOf(value)

	var forms []string
	for _, source := range sources {
		forms = append(forms, variantsOf(source)...)
	}

	if tooManyLines {
		s.overflowed = true
	}

	var fresh []string

	for _, form := range forms {
		if _, ok := s.seen[form]; !ok {
			// Mark now so a form produced twice (value equal to its trimmed
			// form) counts once; undone below if the cap rejects the value.
			s.seen[form] = struct{}{}

			fresh = append(fresh, form)
		}
	}

	if registered+len(fresh) > maxScrubValues {
		for _, form := range fresh {
			delete(s.seen, form)
		}

		s.overflowed = true

		return nil
	}

	return fresh
}

// Scrubbable reports whether Note would record value: it is at least minScrubLen
// bytes long and not blank. A caller that keeps values for a Scrubber later
// asks it first, so it does not keep what the Scrubber would ignore.
func Scrubbable(value string) bool {
	return len(value) >= minScrubLen && strings.TrimSpace(value) != ""
}

// MarkOverflowed makes Overflowed report true. A caller that had to drop a value
// before it reached the Scrubber uses it so the caller of Scrub fails closed.
func (s *Scrubber) MarkOverflowed() {
	if s == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.overflowed = true
}

// Overflowed reports whether a value was dropped because maxScrubValues was
// reached. Callers must then fail closed: the scrubbed text may still hold
// secrets.
func (s *Scrubber) Overflowed() bool {
	if s == nil {
		return false
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.overflowed
}

// Scrub replaces every occurrence of every noted variant in line with Masked.
// Every occurrence is located on the original line, overlapping ones included,
// and each maximal run of covered bytes becomes one Masked: two noted values
// that overlap without nesting (AAAABBBB, BBBBCCCC) leave no tail, and no
// replacement can form a new match. Cost is O(len(line) * number of variants)
// in the worst case.
func (s *Scrubber) Scrub(line string) string {
	if s == nil || line == "" {
		return line
	}

	s.mu.RLock()
	variants := s.variants
	s.mu.RUnlock()

	var covered []bool

	for _, form := range variants {
		for from := 0; ; {
			i := strings.Index(line[from:], form)
			if i < 0 {
				break
			}

			if covered == nil {
				covered = make([]bool, len(line))
			}

			start := from + i
			for j := start; j < start+len(form); j++ {
				covered[j] = true
			}

			// Step one byte, not past the match: an occurrence overlapping this
			// one is found too.
			from = start + 1
		}
	}

	if covered == nil {
		return line
	}

	var b strings.Builder

	for i := 0; i < len(line); {
		if !covered[i] {
			b.WriteByte(line[i])
			i++

			continue
		}

		b.WriteString(Masked)

		for i < len(line) && covered[i] {
			i++
		}
	}

	return b.String()
}

// sourcesOf returns the strings to register for value: the value itself, its
// trimmed form (log lines carry no trailing newline), and, when it spans
// several lines (\n, \r\n or lone \r), each trimmed line of at least
// minScrubLen bytes, because a log line holds at most one of them. It
// over-scrubs on purpose lines such as a PEM "-----END KEY-----" armor: this
// is harmless. At most maxLinesPerValue lines are kept; the bool reports that
// more existed.
func sourcesOf(value string) ([]string, bool) {
	sources := append([]string{value, strings.TrimSpace(value)}, embeddedSecrets(value)...)
	if !strings.ContainsAny(value, "\r\n") {
		return sources, false
	}

	lines := strings.FieldsFunc(value, func(r rune) bool { return r == '\n' || r == '\r' })

	tooMany := len(lines) > maxLinesPerValue
	if tooMany {
		lines = lines[:maxLinesPerValue]
	}

	for _, line := range lines {
		if line = strings.TrimSpace(line); len(line) >= minScrubLen {
			sources = append(sources, line)
		}
	}

	return sources, tooMany
}

// variantsOf returns the deduplicated forms of value to hide: raw, query
// escaped, path escaped and JSON escaped (what encoding/json puts between the
// quotes).
func variantsOf(value string) []string {
	forms := []string{value, url.QueryEscape(value), url.PathEscape(value)}
	// json.Marshal of a string cannot fail; on the impossible error the JSON
	// form is skipped and the other three still apply.
	if encoded, err := json.Marshal(value); err == nil && len(encoded) >= 2 {
		forms = append(forms, string(encoded[1:len(encoded)-1]))
	}

	// An encoder with SetEscapeHTML(false) leaves <, > and & raw.
	var raw bytes.Buffer

	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(value); err == nil {
		if encoded := bytes.TrimSpace(raw.Bytes()); len(encoded) >= 2 {
			forms = append(forms, string(encoded[1:len(encoded)-1]))
		}
	}

	out := forms[:0]

	seen := make(map[string]struct{}, len(forms))
	for _, form := range forms {
		if len(form) < minScrubLen {
			continue
		}

		if _, ok := seen[form]; ok {
			continue
		}

		seen[form] = struct{}{}
		out = append(out, form)
	}

	return out
}
