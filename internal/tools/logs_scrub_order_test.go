package tools

import (
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
)

const (
	// straddleHead starts a secret placed across the shown-rune limit: the
	// part a cut-then-scrub order would leave in the output.
	straddleHead   = "Hd7qZstraddle"
	straddleSecret = straddleHead + "-tail-past-the-display-limit-9f3k"

	// tabHead starts a secret holding a tab, which clean turns into a space.
	tabHead   = "Tb4wXtabbed"
	tabSecret = tabHead + "\tafter-the-tab-k2m8"
)

// get_logs scrubs the raw line before cleaning it. Cleaning first would cut a
// secret that straddles maxTextRunes, or rewrite its tab, so the scrubber
// could no longer match it and the head of the secret would show.
func TestGetLogs_ScrubsBeforeCleaning(t *testing.T) {
	t.Parallel()

	// The secret starts before the cut, its whole head inside the shown runes,
	// and ends well after it.
	straddleLine := strings.Repeat("a", maxTextRunes-len(straddleHead)-10) + " " + straddleSecret
	tabLine := "worker login " + tabSecret + " ok"

	orgs := []clevertest.Org{{
		ID: orgA, Name: "scrub-order",
		Apps: []clevertest.App{{
			ID: appOne, Name: "frontend", Logs: []string{straddleLine, tabLine},
			Env: map[string]string{"API_SECRET": straddleSecret, "WORKER_TOKEN": tabSecret},
		}},
	}}
	h := newHarness(t, withFixture(orgs), withOnlyTools(toolGetLogs))

	var out obj

	raw := resultText(h.ok(toolGetLogs, logArgs(nil), &out))

	for _, head := range []string{straddleHead, tabHead} {
		if strings.Contains(raw, head) {
			t.Errorf("output leaks the head %q of a secret: %s", head, raw)
		}
	}

	got := list(t, out, "lines")
	if len(got) != 2 {
		t.Fatalf("lines = %v, want 2", got)
	}

	if msg := asString(got[1]["message"]); msg != "worker login "+maskedValue+" ok" {
		t.Errorf("tab line = %q, want the secret masked", msg)
	}
}
