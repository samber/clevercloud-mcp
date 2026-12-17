package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/limits"
	"github.com/samber/clevercloud-mcp/internal/mask"
)

const (
	// heavyLines is how many lines the size tests store: more than one answer can
	// hold when each is escape-heavy.
	heavyLines = 200
	// heavyRunes is how many '<' a heavy line holds: each becomes six bytes in
	// JSON ("\u003c"), so a line is near 1.2 KB on the wire while 200 runes long.
	heavyRunes = 190
	// indexWidth is the digits that start a heavy line, so a test knows which line
	// an answer starts with.
	indexWidth = 3

	// Guard pins of the documented caps (docs/security.md, CLAUDE.md).
	wantMaxConcurrentLogReads = 8
	wantLogSlotWait           = 3 * time.Second
	wantMaxLogResponseBytes   = 128 * 1024
)

// heavyLogLines returns n lines that start with their index and are escape-heavy.
func heavyLogLines(n int) []string {
	lines := make([]string, 0, n)
	for i := range n {
		lines = append(lines, fmt.Sprintf("%0*d ", indexWidth, i)+strings.Repeat("<", heavyRunes))
	}

	return lines
}

// heavyFixture is the composite fixture whose first application prints lines.
func heavyFixture(lines []string) []clevertest.Org {
	fx := compositeFixture()
	fx[1].Apps[0].Logs = lines

	return fx
}

// fakeWait stands for the slot wait: it records the waits asked for and fires
// at once (or never), so no test sleeps.
type fakeWait struct {
	mu     sync.Mutex
	asked  []time.Duration
	expire bool
}

func (f *fakeWait) after(d time.Duration) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.asked = append(f.asked, d)

	ch := make(chan time.Time, 1)
	if f.expire {
		ch <- time.Time{}
	}

	return ch
}

func (f *fakeWait) waits() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]time.Duration(nil), f.asked...)
}

func withLogGate(g *logGate) harnessOption {
	return func(c *harnessConfig) { c.deps.logGate = g }
}

func TestLogCapsMatchTheDocumentedNumbers(t *testing.T) {
	t.Parallel()

	if maxConcurrentLogReads != wantMaxConcurrentLogReads || logSlotWait != wantLogSlotWait || maxLogResponseBytes != wantMaxLogResponseBytes {
		t.Errorf("slots %d, wait %s, response %d: docs say %d, %s, %d",
			maxConcurrentLogReads, logSlotWait, maxLogResponseBytes, wantMaxConcurrentLogReads, wantLogSlotWait, wantMaxLogResponseBytes)
	}

	// Both copies of the answer (text block and structured content) fit the cap.
	if logResponseCopies*(logLinesBudgetBytes+logResponseEnvelopeBytes) != maxLogResponseBytes {
		t.Errorf("line budget %d plus envelope %d, twice, is not %d", logLinesBudgetBytes, logResponseEnvelopeBytes, maxLogResponseBytes)
	}
}

// ------------------------------------------------------------------ line budget

func TestLineBudget_TakeAtTheBoundary(t *testing.T) {
	t.Parallel()

	item := logLineItem{Message: "hello"}
	size := lineWireSize(item)

	for _, tc := range []struct {
		name      string
		remaining int
		want      bool
		left      int
	}{
		{"cap-1 does not fit", size - 1, false, size - 1},
		{"cap fits exactly", size, true, 0},
		{"cap+1 fits", size + 1, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			b := &lineBudget{remaining: tc.remaining}
			if got := b.take(item); got != tc.want || b.remaining != tc.left {
				t.Errorf("take = %v, remaining %d, want %v and %d", got, b.remaining, tc.want, tc.left)
			}
		})
	}
}

// A line that does not fit stops the answer: later, smaller lines are not used to
// fill the gap, because next_since could not describe the hole.
func TestBuildLogsOutput_StopsAtTheFirstLineThatDoesNotFit(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	heavy := strings.Repeat("<", heavyRunes)
	size := lineWireSize(logLineItem{Time: start.Format(time.RFC3339Nano), Message: heavy})
	fitting := logLinesBudgetBytes / size

	lines := func(n int) []clever.LogLine {
		out := make([]clever.LogLine, 0, n)
		for i := range n {
			out = append(out, clever.LogLine{Time: start.Add(time.Duration(i) * time.Second), Message: heavy})
		}

		return out
	}

	req := logRequest{id: appOne, limit: maxLogLimit}

	for _, tc := range []struct {
		name          string
		n             int
		wantCount     int
		wantTruncated bool
	}{
		{"one line under the cap", fitting - 1, fitting - 1, false},
		{"the last line that fits", fitting, fitting, false},
		{"one line over the cap", fitting + 1, fitting, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			out := buildLogsOutput(orgA, req, clever.LogPage{Lines: lines(tc.n)}, mask.NewScrubber())
			if out.Count != tc.wantCount || out.Truncated != tc.wantTruncated || out.More != tc.wantTruncated {
				t.Fatalf("count %d truncated %v more %v, want %d %v", out.Count, out.Truncated, out.More, tc.wantCount, tc.wantTruncated)
			}

			if tc.wantTruncated {
				// next_since follows the last returned line: nothing is skipped or repeated.
				want := start.Add(time.Duration(fitting-1)*time.Second + logContinueGap).Format(time.RFC3339Nano)
				if out.NextSince != want {
					t.Errorf("next_since = %q, want %q", out.NextSince, want)
				}
			}
		})
	}
}

// With no room for even the first line, the answer continues from the start of the
// read instead of skipping what was read.
func TestBuildLogsOutput_NoRoomContinuesFromTheStart(t *testing.T) {
	t.Parallel()

	since := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	page := clever.LogPage{Lines: []clever.LogLine{{Time: since, Message: "x"}}, Next: since.Add(time.Hour)}
	req := logRequest{id: appOne, limit: 10, query: clever.LogQuery{Since: since}}

	out := buildLogsOutputWithBudget(orgA, req, page, mask.NewScrubber(), &lineBudget{})
	if out.Count != 0 || !out.Truncated || !out.More || out.NextSince != since.Format(time.RFC3339Nano) {
		t.Fatalf("answer = %+v", out)
	}
}

// ----------------------------------------------------------------- response size

// The text block and the structured content carry the same answer: the pair stays
// under the cap, the answer says it was cut, and next_since continues exactly
// after the last returned line.
func TestLogTools_ResponsePairStaysUnderTheCap(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		tool string
		args obj
	}{
		{toolGetLogs, logArgs(obj{argLimit: maxLogLimit})},
		{toolGetDeploymentLogs, deployLogArgs(obj{argLimit: maxLogLimit, argSince: logSince, argUntil: logUntil})},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, withOnlyTools(tc.tool), withFixture(heavyFixture(heavyLogLines(heavyLines))))

			var out obj

			res := h.ok(tc.tool, tc.args, &out)

			if pair := logResponseCopies * len(resultText(res)); pair > maxLogResponseBytes {
				t.Errorf("the pair weighs %d bytes, cap %d", pair, maxLogResponseBytes)
			}

			lines := list(t, out, "lines")
			if out["truncated"] != true || out["more"] != true || len(lines) == 0 || len(lines) >= heavyLines {
				t.Fatalf("truncated %v more %v lines %d", out["truncated"], out["more"], len(lines))
			}

			// Exactly the lines that fit: one more would have crossed the budget.
			size := lineWireSize(logLineItem{Time: asString(lines[0]["time"]), Instance: asString(lines[0]["instance"]), Message: asString(lines[0]["message"])})
			if len(lines)*size > logLinesBudgetBytes || (len(lines)+1)*size <= logLinesBudgetBytes {
				t.Errorf("%d lines of %d bytes against a %d budget", len(lines), size, logLinesBudgetBytes)
			}

			// Continuing at next_since starts with the line that was cut.
			next := asString(out["next_since"])
			if next == "" {
				t.Fatal("no next_since")
			}

			args := maps.Clone(tc.args)
			args[argSince] = next

			h.ok(tc.tool, args, &out)

			first := asString(list(t, out, "lines")[0]["message"])
			if want := fmt.Sprintf("%0*d ", indexWidth, len(lines)); !strings.HasPrefix(first, want) {
				t.Errorf("continuation starts with %q, want the line %q", first[:indexWidth], want)
			}
		})
	}
}

// Nothing is logged above debug for a cut answer, and no line content is logged.
func TestLogTools_CutAnswerLogsNothingAboveDebugNorContent(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolGetLogs), withFixture(heavyFixture(heavyLogLines(heavyLines))))

	h.ok(toolGetLogs, logArgs(obj{argLimit: maxLogLimit}), nil)

	logs := h.logs.String()
	for _, banned := range []string{`"level":"WARN"`, `"level":"ERROR"`, strings.Repeat("<", 20), `\u003c`} {
		if strings.Contains(logs, banned) {
			t.Errorf("logs hold %q:\n%s", banned, logs)
		}
	}
}

// ----------------------------------------------------------- per-event cap and scrub

// A line over the per-event cap is skipped whole, before any scrub, so a secret
// that straddles the cap never leaves a partial value behind. Offsets sweep the
// cut over the whole secret whatever JSON the event is wrapped in.
func TestLogEventCap_SecretStraddlingTheCapNeverLeaks(t *testing.T) {
	t.Parallel()

	const (
		step     = 3 // smaller than the secret, so every straddle position is hit.
		variants = 14
	)

	lines := make([]string, 0, variants)
	for i := range variants {
		pad := clever.MaxLogEventBytes - 100 + i*step
		lines = append(lines, strings.Repeat("a", pad)+leakDBValue+" tail")
	}

	lines = append(lines, "plain last line")

	h := newHarness(t, withOnlyTools(toolGetLogs), withFixture(heavyFixture(lines)))

	var out obj

	res := h.ok(toolGetLogs, logArgs(obj{argLimit: maxLogLimit}), &out)

	text := resultText(res)
	for n := 4; n <= len(leakDBValue); n++ {
		if prefix := leakDBValue[:n]; strings.Contains(text, prefix) {
			t.Fatalf("the answer holds %q, a prefix of a registered value", prefix)
		}
	}

	skipped := int(asFloat(t, out["skipped_long_lines"]))
	if skipped == 0 {
		t.Error("no line was skipped: the sweep never crossed the per-event cap")
	}

	if got := len(list(t, out, "lines")) + skipped; got != len(lines) {
		t.Errorf("%d lines shown plus %d skipped, stored %d", len(list(t, out, "lines")), skipped, len(lines))
	}

	if last := list(t, out, "lines"); asString(last[len(last)-1]["message"]) != "plain last line" {
		t.Errorf("the stream was not read past the skipped lines: %v", last)
	}
}

// The scrub runs on the whole line before the display cut (200 runes), so a cut
// inside where a secret sat leaves nothing of it.
func TestLogDisplayCut_SecretStraddlingTheCutNeverLeaks(t *testing.T) {
	t.Parallel()

	lines := make([]string, 0, len(leakDBValue))
	for i := 1; i <= len(leakDBValue); i++ {
		lines = append(lines, strings.Repeat("b", maxTextRunes-i)+leakDBValue)
	}

	h := newHarness(t, withOnlyTools(toolGetLogs), withFixture(heavyFixture(lines)))

	res := h.ok(toolGetLogs, logArgs(obj{argLimit: maxLogLimit}), nil)

	text := resultText(res)
	for n := 3; n <= len(leakDBValue); n++ {
		if strings.Contains(text, leakDBValue[:n]) {
			t.Fatalf("the answer holds %q, a prefix of a registered value", leakDBValue[:n])
		}
	}
}

// ----------------------------------------------------------------------- the gate

func TestLogGate_FullReleaseAndWait(t *testing.T) {
	t.Parallel()

	wait := &fakeWait{expire: true}
	gate := newLogGate(2, wait.after)

	first, err := gate.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	second, err := gate.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	// Full: the wait expires at once and the call is refused, naming the wait.
	_, err = gate.acquire(context.Background())

	var te *toolError
	if !errors.As(err, &te) || te.msg != msgLogsBusy || !strings.Contains(te.msg, logSlotWait.String()) {
		t.Fatalf("err = %v, want %q", err, msgLogsBusy)
	}

	if got := wait.waits(); len(got) != 1 || got[0] != logSlotWait {
		t.Errorf("waited %v, want one wait of %s", got, logSlotWait)
	}

	// A released slot is taken at once, with no wait.
	first()

	third, err := gate.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}

	if got := len(wait.waits()); got != 1 {
		t.Errorf("%d waits, a free slot must not wait", got)
	}

	second()
	third()

	// Everything released: all slots are free again.
	for range 2 {
		if _, err := gate.acquire(context.Background()); err != nil {
			t.Fatalf("slot not freed: %v", err)
		}
	}
}

func TestLogGate_CancelWhileWaitingEndsTheWait(t *testing.T) {
	t.Parallel()

	wait := &fakeWait{} // never fires: only the context can end the wait.
	gate := newLogGate(1, wait.after)

	if _, err := gate.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := gate.acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	// The slot taken before is still held: cancelling a waiter freed nothing.
	if len(gate.slots) != 1 {
		t.Errorf("%d slots held, want 1", len(gate.slots))
	}
}

func TestLogGate_NilGateAdmitsEveryCall(t *testing.T) {
	t.Parallel()

	var gate *logGate

	release, err := gate.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	release()
}

// The gate is released when the handler returns, success or failure.
func TestLogTools_ReleaseTheSlotWhenTheCallEnds(t *testing.T) {
	t.Parallel()

	wait := &fakeWait{expire: true}
	gate := newLogGate(1, wait.after)
	h := newHarness(t, withOnlyTools(toolGetLogs), withFixture(logsFixture([]string{linePlain}, nil)), withLogGate(gate))

	h.ok(toolGetLogs, logArgs(nil), nil)
	h.ok(toolGetLogs, logArgs(nil), nil)

	// A failing call (unknown application) releases too.
	h.failText(toolGetLogs, logArgs(obj{argApp: compAppMissing}))
	h.ok(toolGetLogs, logArgs(nil), nil)

	if len(gate.slots) != 0 {
		t.Errorf("%d slot(s) still held", len(gate.slots))
	}
}

// With every slot taken the three log tools answer a retryable refusal naming the
// wait, send nothing upstream and charge only the pipeline's own token.
func TestLogTools_RefusedWhenEverySlotIsTaken(t *testing.T) {
	t.Parallel()

	const burst = 20

	for _, tc := range []struct {
		tool string
		args obj
	}{
		{toolGetLogs, logArgs(nil)},
		{toolSearchLogs, searchArgs(nil)},
		{toolGetDeploymentLogs, deployLogArgs(nil)},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			wait := &fakeWait{expire: true}
			gate := newLogGate(1, wait.after)
			h := newHarness(t, withOnlyTools(tc.tool, toolListOrganisations), withFixture(compositeFixture()),
				withLogGate(gate), withLimiter(limits.New(burst, testRateBudget)))

			release, err := gate.acquire(context.Background())
			if err != nil {
				t.Fatal(err)
			}

			if got := h.failText(tc.tool, tc.args); got != msgLogsBusy {
				t.Fatalf("error = %q, want %q", got, msgLogsBusy)
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Errorf("%d request(s) sent for a refused call", n)
			}

			left := 0

			for range burst {
				if h.call(toolListOrganisations, obj{}).IsError {
					break
				}

				left++
			}

			// Every probe above took one token and the last one was refused: what is
			// missing from the burst is what the refused call took.
			if spent := burst - left; spent != 1 {
				t.Errorf("the refused call cost %d token(s), want 1", spent)
			}

			for _, banned := range []string{`"level":"WARN"`, `"level":"ERROR"`} {
				if strings.Contains(h.logs.String(), banned) {
					t.Errorf("a busy refusal is logged above info: %s", h.logs.String())
				}
			}

			// The refused call took no slot of its own: freeing ours empties the gate.
			release()

			if len(gate.slots) != 0 {
				t.Errorf("%d slot(s) held after the release", len(gate.slots))
			}
		})
	}
}
