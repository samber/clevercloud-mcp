package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mask"
)

// Raw secret values must leave memory once their TTL is over: an expired
// entry is dropped when read, every put sweeps the expired ones, and the
// server's sweep empties what nobody reads again.
func TestScrubCache_ExpiredEntriesLeaveMemory(t *testing.T) {
	t.Parallel()

	c := newScrubCache()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	k1 := scrubKey{user: "u1", org: orgA, id: appOne}
	k2 := scrubKey{user: "u1", org: orgA, id: appTwo}

	c.put(k1, []string{"s3cr3t-1"})

	now = now.Add(envScrubTTL)

	if _, ok := c.get(k1); ok || len(c.entries) != 0 {
		t.Fatalf("expired entry kept: %d entries", len(c.entries))
	}

	c.put(k1, []string{"s3cr3t-1"})

	now = now.Add(envScrubTTL)

	c.put(k2, []string{"s3cr3t-2"})

	if _, kept := c.entries[k1]; kept || len(c.entries) != 1 {
		t.Fatalf("a put left an expired entry: %d entries", len(c.entries))
	}

	now = now.Add(envScrubTTL)

	c.sweep()

	if len(c.entries) != 0 {
		t.Fatalf("sweep left %d expired entries", len(c.entries))
	}
}

// The server's sweeper stops with its context.
func TestServerRun_StopsWithContext(t *testing.T) {
	t.Parallel()

	s := newServer(offlineDeps(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		s.Run(ctx)
		close(done)
	}()

	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

// A line padded with format characters (dropped by clean, so the assistant
// sees the text right after them) must have a noted value straddling byte
// 4096 scrubbed: the cap may never cut a secret before the scrub sees it.
func TestGetLogs_SecretPastTheByteCapIsScrubbed(t *testing.T) {
	t.Parallel()

	// 2046 soft hyphens are 4092 bytes: the value starts right before byte 4096.
	line := strings.Repeat("\u00ad", 2046) + "x" + leakDBValue + " tail"

	h := newHarness(t, withFixture(logsFixture([]string{line}, nil)), withOnlyTools(toolGetLogs))

	var out obj

	res := h.ok(toolGetLogs, logArgs(nil), &out)

	raw := resultText(res)
	if strings.Contains(raw, leakDBValue[:len(leakDBValue)-1]) {
		t.Fatalf("output holds the secret minus its tail: %s", raw)
	}

	lines := list(t, out, "lines")
	if len(lines) != 1 || !strings.Contains(asString(lines[0]["message"]), maskedValue) {
		t.Fatalf("lines = %v, want the masked line", lines)
	}
}

// The filter matches what the assistant is shown: text cut away by clean (past
// its rune limit) can never be tested for.
func TestGetLogs_FilterSeesOnlyShownText(t *testing.T) {
	t.Parallel()

	hidden := strings.Repeat("a", 2*maxTextRunes) + "HIDDENTAIL"
	h := newHarness(t, withFixture(logsFixture([]string{hidden, "visible line"}, nil)), withOnlyTools(toolGetLogs))

	var out obj

	h.ok(toolGetLogs, logArgs(obj{argFilter: "HIDDENTAIL"}), &out)

	if n := len(list(t, out, "lines")); n != 0 {
		t.Fatalf("%d line(s) matched text the answer never shows", n)
	}
}

// Line and paragraph separators break lines in some renderers, like the
// control characters clean replaces.
func TestClean_LineAndParagraphSeparators(t *testing.T) {
	t.Parallel()

	if got := clean("a\u2028b\u2029c"); got != "a b c" {
		t.Fatalf("clean = %q, want separators as spaces", got)
	}
}

// clean's scan is bounded: dropped characters count toward it, so a huge run
// of format characters cannot make it walk an unbounded line.
func TestClean_ScanIsBounded(t *testing.T) {
	t.Parallel()

	got := clean(strings.Repeat("\u00ad", maxCleanScanRunes) + "after")
	if strings.Contains(got, "after") {
		t.Fatalf("clean scanned past its bound: %q", got)
	}
}

// A 404 or a 403 on the environment read keeps its own message: nothing was
// read, and "retry later" would send the assistant into a loop.
func TestUnscrubbable_KeepsNotFoundAndForbidden(t *testing.T) {
	t.Parallel()

	for kind, want := range map[clever.Kind]string{clever.KindNotFound: msgNotFound, clever.KindForbidden: msgForbidden} {
		if got := unscrubbable(&clever.Error{Kind: kind}).Error(); got != want {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}

	if got := unscrubbable(&clever.Error{Kind: clever.KindUpstream}).Error(); got != msgLogsUnscrubbable {
		t.Errorf("upstream failure: %q, want %q", got, msgLogsUnscrubbable)
	}
}

// An overflowing scrubber is permanent for that resource: its message must not
// ask for a retry.
func TestGetLogs_OverflowMessageDoesNotSayRetry(t *testing.T) {
	t.Parallel()

	if strings.Contains(msgLogsScrubOverflow, "retry") {
		t.Fatalf("overflow message asks for a retry: %q", msgLogsScrubOverflow)
	}
}

// A filtered page cut at the limit whose last kept line has no time still
// gives a way to continue: next_since is set whenever more is true.
func TestBuildLogsOutput_MoreAlwaysHasNextSince(t *testing.T) {
	t.Parallel()

	stamped := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	page := clever.LogPage{
		Lines: []clever.LogLine{
			{Time: stamped, Message: "hit one"},
			{Message: "hit two"},
			{Message: "hit three"},
		},
		More: true,
		Next: stamped.Add(time.Hour),
	}

	req := logRequest{kind: grants.KindApp, id: appOne, limit: 2, filter: "hit"}

	out := buildLogsOutput(orgA, req, page, mask.NewScrubber())
	if out.More && out.NextSince == "" {
		t.Fatalf("more without next_since: %+v", out)
	}

	// With no stamped line at all, the window's own continuation is used.
	page.Lines[0].Time = time.Time{}

	out = buildLogsOutput(orgA, req, page, mask.NewScrubber())
	if out.More && out.NextSince == "" {
		t.Fatalf("more without next_since: %+v", out)
	}
}

// Duplicate items are not redeployed twice: the second is reported as a
// duplicate, sends nothing and pays nothing.
func TestRedeploy_DuplicateItemsCollapse(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy))

	var out obj

	h.ok(toolRedeploy, items(item(orgA, appOne), item(orgA, appTwo), item(orgA, appOne)), &out)

	results := list(t, out, "results")
	if len(results) != 3 || results[2]["status"] != statusItemError || !strings.Contains(asString(results[2]["error"]), "duplicate of item 0") {
		t.Fatalf("results = %v", results)
	}

	if n := len(fakeOps(h, opRedeploy)); n != 2 {
		t.Fatalf("%d POSTs, want one per distinct application", n)
	}
}

// A redeploy canceled while its POST was in flight may have started: the item
// says so instead of a bare "canceled".
func TestRedeploy_CanceledInFlightMayHaveApplied(t *testing.T) {
	t.Parallel()

	redeployPath := "/v2/organisations/" + orgA + "/applications/" + appOne + "/instances"
	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy), withFake(clevertest.WithDelay(redeployPath, time.Second)))

	uc, err := h.clients.Client(context.Background(), testUserID, writeAll())
	if err != nil {
		t.Fatal(err)
	}

	// A cancel, not a deadline: a deadline already maps to "unreachable, may
	// have been applied".
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stop := time.AfterFunc(100*time.Millisecond, cancel)
	defer stop.Stop()

	out, err := redeploy(ctx, uc, redeployInput{Items: []redeployItem{{OrganisationID: orgA, ApplicationID: appOne}}})
	if err != nil {
		t.Fatal(err)
	}

	if got := out.Results[0].Error; !strings.Contains(got, msgMaybeApplied) {
		t.Fatalf("item error = %q, want the may-have-applied warning", got)
	}
}

// A panic in the gate or the list filter (here the store driver) answers that
// one request with an internal error; the process and other calls go on.
func TestGate_PanicIsRecovered(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolGetLogs))

	h.grants.mu.Lock()
	h.grants.panics = true
	h.grants.mu.Unlock()

	if text := h.failText(toolGetLogs, logArgs(nil)); text != msgInternal {
		t.Errorf("tools/call answer = %q, want %q", text, msgInternal)
	}

	if _, err := h.session.ListTools(context.Background(), nil); err == nil || !strings.Contains(err.Error(), msgInternal) {
		t.Errorf("tools/list err = %v, want %q", err, msgInternal)
	}

	h.grants.mu.Lock()
	h.grants.panics = false
	h.grants.mu.Unlock()

	if _, err := h.session.ListTools(context.Background(), nil); err != nil {
		t.Errorf("the server did not survive: %v", err)
	}
}

// Every answer but a listen stream gets a write deadline, so a client that
// stops reading cannot hold its handler until shutdown.
func TestBoundWrites_SetsDeadlineExceptForListen(t *testing.T) {
	t.Parallel()

	s := newServer(offlineDeps(), nil)
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) { return nil, nil }

	for method, want := range map[string]bool{methodToolsCall: true, methodToolsList: true, methodSubscriptionsListen: false} {
		var got time.Time

		ctx := context.WithValue(context.Background(), writeDeadlineKey{}, func(d time.Time) error {
			got = d

			return nil
		})

		if _, err := s.boundWrites(next)(ctx, method, nil); err != nil {
			t.Fatal(err)
		}

		if set := !got.IsZero(); set != want {
			t.Errorf("%s: deadline set = %v, want %v", method, set, want)
		}

		if want && time.Until(got) > mcpWriteTimeout {
			t.Errorf("%s: deadline %v beyond mcpWriteTimeout", method, got)
		}
	}
}
