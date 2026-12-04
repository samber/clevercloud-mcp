package clever

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// capText bounds untrusted log text: the cut lands on a rune boundary within
// the limit and is marked.
func TestCapText(t *testing.T) {
	t.Parallel()

	// limit is a log line's old cap, a realistic bound to cut at.
	const limit = 4096

	if got := capText("short", limit); got != "short" {
		t.Fatalf("short text changed: %q", got)
	}

	exact := strings.Repeat("a", limit)
	if got := capText(exact, limit); got != exact {
		t.Fatal("text of exactly the limit was cut")
	}

	long := strings.Repeat("a", limit+10)

	got := capText(long, limit)
	if len(got) > limit || !strings.HasSuffix(got, truncationMark) {
		t.Fatalf("len = %d, mark = %v; want <= %d and the mark", len(got), strings.HasSuffix(got, truncationMark), limit)
	}

	// A multi-byte rune straddling the cut is dropped whole, never split.
	multi := strings.Repeat("é", limit)

	got = capText(multi, limit)
	if len(got) > limit || !utf8.ValidString(got) || !strings.HasSuffix(got, truncationMark) {
		t.Fatalf("len = %d, valid = %v; want a valid marked cut within %d bytes", len(got), utf8.ValidString(got), limit)
	}
}
