package clever

import (
	"testing"
	"time"
)

// Clever Cloud answers expiresAt in RFC 3339 with nanoseconds; a Java-style
// "[UTC]" zone suffix must be accepted too.
func TestParseExpiry(t *testing.T) {
	t.Parallel()

	want := time.Date(2026, 12, 24, 5, 33, 48, 160211814, time.UTC)

	for _, in := range []string{
		"2026-12-24T05:33:48.160211814Z",
		"2026-12-24T05:33:48.160211814Z[UTC]",
		"2026-12-24T06:33:48.160211814+01:00",
	} {
		got, err := parseExpiry(in)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseExpiry(%q) = %v, %v; want %v", in, got, err, want)
		}
	}

	for _, in := range []string{"", "[UTC]", "2026-12-24", "2026-12-24T05:33:48Z[Europe/Paris]", "1798090428"} {
		if _, err := parseExpiry(in); err == nil {
			t.Errorf("parseExpiry(%q): want an error", in)
		}
	}
}
