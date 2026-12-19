package clever_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/samber/clevercloud-mcp/internal/clever"
)

const (
	parserOrg = "orga_a"
	parserApp = "app_1"
)

// Syntax the parser reads in several ways must end either pinned or refused,
// never as a selector for another resource.
func TestScopeQuery_ParserEdgeCasesAreAcceptedPinned(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		query  string
		groups int
	}{
		{"single quoted own id", "cpu_usage_percent{app_id='app_1'}", 1},
		{"backtick own id", "cpu_usage_percent{app_id=`app_1`}", 1},
		{"escaped own id", `cpu_usage_percent{app_id="app_\x31"}`, 1},
		{"uppercase label is another label", `cpu_usage_percent{APP_ID="app_2"}`, 1},
		{"relabelling function", `label_set(cpu_usage_percent, "app_id", "app_2")`, 1},
		{"label_replace", `label_replace(cpu_usage_percent, "app_id", "app_2", "instance", ".*")`, 1},
		{"on and group_left", "cpu_usage_percent * on (instance) group_left mem_used_percent", 2},
		{"ignoring", "cpu_usage_percent / ignoring (instance) mem_used_percent", 2},
		{"at modifier", "cpu_usage_percent @ 1700000000", 1},
		{"offset and subquery default step", "max_over_time(cpu_usage_percent[1h:]) offset 5m", 1},
		{"keep_metric_names", "rate(net_rx_bytes_rate[5m]) keep_metric_names", 1},
		{"union", "union(cpu_usage_percent, mem_used_percent)", 2},
		{"default operator", "cpu_usage_percent default mem_used_percent", 2},
		{"if operator", "cpu_usage_percent if mem_used_percent", 2},
		{"comment hides nothing", "cpu_usage_percent # {app_id=\"app_2\"}", 1},
		{"newlines", "cpu_usage_percent\n+\nmem_used_percent", 2},
		{"selector next to a scalar function", "vector(1) or cpu_usage_percent", 1},
		{"count_values", `count_values("v", cpu_usage_percent)`, 1},
		{"topk", "topk(3, cpu_usage_percent)", 1},
		{"histogram", "histogram_quantile(0.9, sum by (le) (rate(req_duration_bucket[5m])))", 1},
		{"without is not with", "sum without (instance) (cpu_usage_percent)", 1},
		{"with inside a string", `cpu_usage_percent{instance="start with it"}`, 1},
		{"with inside a backtick string", "cpu_usage_percent{instance=`with`}", 1},
		{"with inside a comment", "cpu_usage_percent # with (x = y) x", 1},
		{"identifier that contains with", "sum_with_x or cpu_usage_percent", 2},
		{"regexp with an escaped dot", `cpu_usage_percent{instance=~"foo\\.bar"}`, 1},
		{"escaped quote inside a string", `cpu_usage_percent{instance="a\"b"}`, 1},
		{"escaped quote inside a single quoted string", `cpu_usage_percent{instance='a\'b'}`, 1},
		{"escaped backslash then closing quote", `cpu_usage_percent{instance="a\\"}`, 1},
		{"quote inside a comment", "cpu_usage_percent # it's \"x\" `y`\n+ mem_used_percent", 2},
		{"deep nesting", strings.Repeat("(", 100) + "cpu_usage_percent" + strings.Repeat(")", 100), 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scoped, err := clever.ScopeQuery(tc.query, parserOrg, parserApp)
			if err != nil {
				t.Fatalf("ScopeQuery(%q) = %v", tc.query, err)
			}

			total, pinned := pinnedGroups(t, scoped, parserOrg, parserApp)
			if total != tc.groups || pinned != tc.groups {
				t.Errorf("ScopeQuery(%q) = %q: %d groups, %d pinned, want %d of each", tc.query, scoped, total, pinned, tc.groups)
			}
		})
	}
}

func TestScopeQuery_ParserEdgeCasesAreRefused(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		query string
	}{
		{"single quoted foreign id", "cpu_usage_percent{app_id='app_2'}"},
		{"backtick foreign id", "cpu_usage_percent{app_id=`app_2`}"},
		{"escaped foreign id", `cpu_usage_percent{app_id="app_\x32"}`},
		{"unicode escaped foreign id", `cpu_usage_percent{app_id="app_\u0032"}`},
		{"fullwidth digit", `cpu_usage_percent{app_id="app_１"}`},
		{"duplicate with another value", `cpu_usage_percent{app_id="app_1",app_id="app_2"}`},
		{"duplicate owner with another value", `cpu_usage_percent{owner_id="orga_a",owner_id="orga_b"}`},
		{"empty value", `cpu_usage_percent{app_id=""}`},
		{"missing label test", `cpu_usage_percent{app_id!~".+"}`},
		{"foreign id in an or group", `{__name__="cpu_usage_percent" or app_id="app_2"}`},
		{"foreign id behind on()", `cpu_usage_percent * on (instance) mem_used_percent{app_id="app_2"}`},
		{"foreign id in a union", `union(cpu_usage_percent, mem_used_percent{owner_id="orga_b"})`},
		{"foreign id in a default operand", `cpu_usage_percent default mem_used_percent{app_id="app_2"}`},
		{"foreign id at an offset", `cpu_usage_percent offset 5m or mem_used_percent{app_id="app_2"} offset 1h`},
		{"foreign id in a topk argument", `topk(3, cpu_usage_percent{app_id=~"app_2|app_3"})`},
		{"no selector but scalar functions", "time() + vector(1)"},
		{"only a number", "42"},
		{"only a string", `"app_1"`},
		{"quoted label name", `{"app_id"="app_2"}`},
		{"with bomb", withBomb(40)},
		{"with after a string", `cpu_usage_percent{instance="a"} or WITH (x = cpu_usage_percent) x`},
		{"with after an escaped quote", `cpu_usage_percent{instance="a\"b"} or WITH (x = cpu_usage_percent) x`},
		{"escaped double quote hides a with bomb", escapedBomb(`"`, "WITH")},
		{"escaped double quote, lower case keyword", escapedBomb(`"`, "with")},
		{"escaped single quote hides a with bomb", escapedBomb(`'`, "with")},
		{"escaped backtick hides a with bomb", escapedBomb("`", "with")},
		{"escaped quote in the middle of an identifier", "ab\\\"c + " + withBomb(escapedBombLevels) + " + d\\\"e"},
		{"escaped spelling of the keyword", `w\x69th (a0 = cpu_usage_percent, a1 = a0 + a0) a1`},
		{"escaped spelling hidden behind an escaped quote", escapedBomb(`"`, `w\x69th`)},
		{"backslash outside a string", `cpu_usage_percent\ + mem_used_percent`},
		{"backslash escaped identifier", `cpu\_usage_percent`},
		{"comment then escaped quote bomb", "x # \"\n" + escapedBomb(`"`, "with")},
		{"nul byte", "cpu_usage_percent\x00"},
		{"invalid utf-8", "cpu_usage_percent{instance=\"\xff\xfe\"}"},
		{"backtick string with an escaped backtick is not a string of the parser", "cpu_usage_percent{instance=`a\\`b`}"},
		{"unterminated string", `cpu_usage_percent{instance="a}`},
		{"unterminated selector", "cpu_usage_percent{"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scoped, err := clever.ScopeQuery(tc.query, parserOrg, parserApp)
			if !errors.Is(err, clever.ErrInvalidQuery) || scoped != "" {
				t.Errorf("ScopeQuery(%q) = %q, %v; want ErrInvalidQuery", tc.query, scoped, err)
			}
		})
	}
}

// withBomb is a query of a few hundred characters whose WITH templates expand
// to 2^n copies of one selector.
func withBomb(n int) string {
	var b strings.Builder

	b.WriteString("WITH (a0 = cpu_usage_percent")

	for i := 1; i < n; i++ {
		fmt.Fprintf(&b, ", a%d = a%d + a%d", i, i-1, i-1)
	}

	fmt.Fprintf(&b, ") a%d", n-1)

	return b.String()
}

// escapedBombLevels is the depth of the escaped-quote bombs of the tests: 14
// doubling levels expand to about 77 MiB, never more, so a regression costs a
// failing test and not the machine.
const escapedBombLevels = 14

// escapedBomb is a WITH bomb that the parser reads as code but a lexer that
// takes every quote for a string start reads as one long string: the opening
// and closing quotes are escaped, so they belong to identifiers.
func escapedBomb(quote, keyword string) string {
	bomb := withBomb(escapedBombLevels)
	bomb = keyword + strings.TrimPrefix(bomb, "WITH")

	return `a\` + quote + " + " + bomb + ` + b\` + quote
}

// The escaped-quote bomb is refused before any parsing work: the parser would
// spend 77 MiB and 0.15 s on it, so a fast answer proves it never ran.
func TestScopeQuery_EscapedQuoteBombIsRefusedBeforeParsing(t *testing.T) {
	t.Parallel()

	const budget = 20 * time.Millisecond

	for _, quote := range []string{`"`, `'`, "`"} {
		query := escapedBomb(quote, "with")

		start := time.Now()
		scoped, err := clever.ScopeQuery(query, parserOrg, parserApp)
		elapsed := time.Since(start)

		if !errors.Is(err, clever.ErrInvalidQuery) || scoped != "" {
			t.Errorf("quote %s: ScopeQuery = %q, %v; want ErrInvalidQuery", quote, scoped, err)
		}

		if elapsed > budget {
			t.Errorf("quote %s: refusal took %s, want under %s", quote, elapsed, budget)
		}
	}
}

// Inputs that are expensive for a parser must be refused or answered at once; a
// hang here would stall the request and a CPU.
func TestScopeQuery_PathologicalInputsAreFast(t *testing.T) {
	t.Parallel()

	const budget = 3 * time.Second

	inputs := map[string]string{
		"with bomb":                 withBomb(60),
		"escaped quote bomb":        escapedBomb(`"`, "with"),
		"escaped single quote bomb": escapedBomb("'", "with"),
		"escaped backtick bomb":     escapedBomb("`", "with"),
		"deep parens":               strings.Repeat("(", 900) + cpuSeries + strings.Repeat(")", 900),
		"long chain":                strings.Repeat(cpuSeries+" + ", 90) + cpuSeries,
		"nested functions":          strings.Repeat("abs(", 400) + cpuSeries + strings.Repeat(")", 400),
		"nested subqueries": strings.Repeat("max_over_time(", 100) + cpuSeries +
			strings.Repeat("[1h:1m])", 100),
		"many or groups": "{" + strings.Repeat(`__name__="cpu_usage_percent",instance="a" or `, 40) + `__name__="x"}`,
	}

	for name, query := range inputs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			done := make(chan struct{})

			go func() {
				defer close(done)

				_, _ = clever.ScopeQuery(query, parserOrg, parserApp)
			}()

			select {
			case <-done:
			case <-time.After(budget):
				t.Fatalf("ScopeQuery still running after %s on %d bytes", budget, len(query))
			}
		})
	}
}

// Scoping an already scoped query changes nothing: the rewrite adds no matcher twice.
func TestScopeQuery_IsIdempotent(t *testing.T) {
	t.Parallel()

	queries := []string{
		cpuSeries,
		"sum by (instance) (rate(net_rx_bytes_rate[5m]))",
		"max_over_time(rate(net_rx_bytes_rate[5m])[1h:5m])",
		`{__name__="cpu_usage_percent",instance="a" or __name__="mem_used_percent",instance="b"}`,
	}

	for _, q := range queries {
		first, err := clever.ScopeQuery(q, parserOrg, parserApp)
		if err != nil {
			t.Fatalf("ScopeQuery(%q) = %v", q, err)
		}

		again, err := clever.ScopeQuery(first, parserOrg, parserApp)
		if err != nil {
			t.Fatalf("ScopeQuery(%q) = %v", first, err)
		}

		if first != again {
			t.Errorf("not idempotent: %q then %q", first, again)
		}
	}
}

func TestScopeQuery_OtherResourceGetsItsOwnPin(t *testing.T) {
	t.Parallel()

	scoped, err := clever.ScopeQuery(cpuSeries, "orga_b", "app_9")
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(scoped, parserApp) || strings.Contains(scoped, parserOrg) {
		t.Errorf("%q names another resource", scoped)
	}

	if total, pinned := pinnedGroups(t, scoped, "orga_b", "app_9"); total != 1 || pinned != 1 {
		t.Errorf("%q: %d groups, %d pinned", scoped, total, pinned)
	}
}

// fuzzBudget is how long one fuzzed query may take: far above a normal parse
// (microseconds), so only a pathological input trips it.
const fuzzBudget = 2 * time.Second

// scopeWithin runs ScopeQuery and fails the test when it outlasts budget.
func scopeWithin(t *testing.T, query string, budget time.Duration) (string, error) {
	t.Helper()

	type answer struct {
		scoped string
		err    error
	}

	ch := make(chan answer, 1)

	go func() {
		scoped, err := clever.ScopeQuery(query, parserOrg, parserApp)
		ch <- answer{scoped, err}
	}()

	select {
	case a := <-ch:
		return a.scoped, a.err
	case <-time.After(budget):
		t.Fatalf("ScopeQuery still running after %s on %q", budget, query)

		return "", nil
	}
}

// FuzzScopeQuery holds the invariant of the whole parser wall: whatever the
// text, ScopeQuery never panics, a refusal is ErrInvalidQuery with no text, and
// an accepted query has every selector group pinned to the granted ids.
func FuzzScopeQuery(f *testing.F) {
	for _, seed := range []string{
		"", cpuSeries, "{}", `{__name__=~".+"}`, "sum(rate(x[5m]))", `x{app_id="app_2"}`, `x{app_id=~".+"}`,
		"x or y", "x offset 1h", "max_over_time(x[1h:5m])", "WITH (a = x) a + a", withBomb(30), "1 + 1", "x{", "\x00", "(((x)))",
		`label_set(x, "app_id", "app_2")`, `{"app_id"="app_2"}`, "x # comment", "x @ 100",
		escapedBomb(`"`, "with"), escapedBomb("'", "WITH"), escapedBomb("`", "with"), `w\x69th (a = x) a`, `a\" + x + b\"`,
		`x{l="a\"b"}`, "x{l=`a\\`b`}", `x # "` + "\nx", `\"`, `a\`,
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, query string) {
		scoped, err := scopeWithin(t, query, fuzzBudget)
		if err != nil {
			if !errors.Is(err, clever.ErrInvalidQuery) || scoped != "" {
				t.Fatalf("refusal of %q = %q, %v", query, scoped, err)
			}

			return
		}

		if !utf8.ValidString(scoped) {
			t.Fatalf("scoped query of %q is not valid UTF-8: %q", query, scoped)
		}

		total, pinned := pinnedGroups(t, scoped, parserOrg, parserApp)
		if total == 0 || total != pinned {
			t.Fatalf("ScopeQuery(%q) = %q: %d groups, %d pinned", query, scoped, total, pinned)
		}
	})
}
