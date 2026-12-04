package mask

import (
	"strings"
	"testing"
)

// hugeValue is a 4 MiB value that holds every hint the shape regexps look for
// (`://`, `@`, `=`, `eyJ`, `@tcp(`) without being a credential.
func hugeValue() string {
	const size = 4 << 20

	head := "see https://example.com/docs and mail@example.com, a=b eyJ x@tcp( "

	return head + strings.Repeat("x", size-len(head))
}

func TestEnvValue_OversizedValueIsMaskedWithoutInspection(t *testing.T) {
	t.Parallel()

	if got := EnvValue("FOO", hugeValue()); got != Masked {
		t.Fatalf("EnvValue on a 4 MiB value = %d bytes, want %q", len(got), Masked)
	}
}

func TestEnvValue_SizeCapPivot(t *testing.T) {
	t.Parallel()

	atCap := strings.Repeat("a", maxInspectLen)
	if got := EnvValue("FOO", atCap); got != atCap {
		t.Errorf("EnvValue on a plain value of exactly maxInspectLen bytes was masked")
	}

	overCap := atCap + "a"
	if got := EnvValue("FOO", overCap); got != Masked {
		t.Errorf("EnvValue on a plain value of maxInspectLen+1 bytes = unchanged, want %q", Masked)
	}
}

// An oversized value registers only its raw and escaped forms: the shape
// regexps never run on it, so a password inside it is not registered on its
// own. The whole value still is.
func TestScrubber_OversizedValueSkipsShapeRegexps(t *testing.T) {
	t.Parallel()

	const password = "p4ssw0rd-inside-huge"

	value := "postgres://user:" + password + "@db.example.com/app " + hugeValue()

	s := NewScrubber()
	s.NoteAll([]string{value})

	if got := s.Scrub("login " + password); !strings.Contains(got, password) {
		t.Fatalf("embedded password registered: the shape regexps ran on an oversized value (%q)", got)
	}

	if got := s.Scrub(value); got != Masked {
		t.Fatalf("oversized value itself not scrubbed (%d bytes left)", len(got))
	}
}

// Below the cap the embedded password is still registered on its own.
func TestScrubber_SmallValueStillRegistersEmbeddedPassword(t *testing.T) {
	t.Parallel()

	const password = "p4ssw0rd-inside-small"

	s := NewScrubber()
	s.NoteAll([]string{"postgres://user:" + password + "@db.example.com/app"})

	if got := s.Scrub("login " + password); strings.Contains(got, password) {
		t.Fatalf("embedded password not scrubbed: %q", got)
	}
}

// The `@` fast path: a value with `://` but no `@` cannot hold a credential URL.
func TestEmbeddedSecrets_NoAtSignNoCredentialURL(t *testing.T) {
	t.Parallel()

	if got := embeddedSecrets("https://host:pass/path"); len(got) != 0 {
		t.Fatalf("embeddedSecrets without @ = %q, want none", got)
	}
}
