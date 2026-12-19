package clever

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/VictoriaMetrics/metricsql"
)

// ErrInvalidQuery marks a PromQL query the server refuses before any request:
// it does not parse, it is too long, it selects nothing, or it names another
// organisation or resource. The wrapped text is safe to show the assistant.
var ErrInvalidQuery = errors.New("invalid PromQL query")

const (
	// MaxQueryLen caps a query in bytes: the parser, the rewrite and the proxy
	// all cost more with a longer text, and no honest metrics query needs more.
	MaxQueryLen = 2000
	// maxParseErrLen caps the parser's message echoed back: it may quote the
	// query, which is the caller's own text but can be long.
	maxParseErrLen = 200
	// maxParsedLen caps the text of the parsed expression, in bytes: a query of
	// MaxQueryLen characters serializes to far less, so only a template expansion
	// the text check missed gets near it. It is a second layer, not the guard.
	maxParsedLen = 16 << 10
)

// ScopeQuery parses a PromQL (or MetricsQL) query and pins every selector in it
// to one organisation and one resource: it adds owner_id="org" and
// app_id="id" to every label group of every selector, subqueries, functions,
// binary operands and "or" groups included. A matcher the caller wrote on
// owner_id or app_id is accepted only when it is the same equality; anything
// else (another id, a regexp, a negation) is refused, never rewritten. The
// result is parsed again and checked, so the text that leaves this function is
// the text that was verified. Both ids must already match idPattern.
func ScopeQuery(query, org, id string) (string, error) {
	if !idPattern.MatchString(org) || !idPattern.MatchString(id) {
		return "", fmt.Errorf("%w: bad organisation or resource id", ErrInvalidQuery)
	}

	q := strings.TrimSpace(query)

	if err := checkQueryText(q); err != nil {
		return "", err
	}

	expr, err := metricsql.Parse(q)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrInvalidQuery, truncate(err.Error(), maxParseErrLen))
	}

	if err := checkParsedSize(expr); err != nil {
		return "", err
	}

	var (
		selectors int
		failure   error
	)

	metricsql.VisitAll(expr, func(e metricsql.Expr) {
		me, ok := e.(*metricsql.MetricExpr)
		if !ok || failure != nil {
			return
		}

		selectors++

		if err := pinSelector(me, org, id); err != nil {
			failure = err
		}
	})

	if failure != nil {
		return "", failure
	}

	if selectors == 0 {
		return "", fmt.Errorf("%w: it selects no metric; start from a metric name such as cpu_usage_percent", ErrInvalidQuery)
	}

	scoped := string(expr.AppendString(nil))

	if err := verifyScoped(scoped, org, id); err != nil {
		return "", err
	}

	return scoped, nil
}

// checkParsedSize refuses an expression whose serialized text is longer than
// maxParsedLen. The parser has already spent its memory by then; this keeps what
// a missed template expanded to from being walked, rewritten and sent.
func checkParsedSize(expr metricsql.Expr) error {
	if n := len(expr.AppendString(nil)); n > maxParsedLen {
		return fmt.Errorf("%w: the query expands to more than %d characters; write a shorter expression", ErrInvalidQuery, maxParsedLen)
	}

	return nil
}

// checkQueryText refuses the texts the parser must never see: empty, too long,
// not UTF-8 (the parser would pass invalid bytes through as replacement
// characters), holding a backslash outside a string, or holding a WITH template
// (the parser expands those itself, and a few hundred characters of nested
// templates expand to billions of nodes; no limit can be set inside the parser).
func checkQueryText(q string) error {
	switch {
	case q == "":
		return fmt.Errorf("%w: the query is empty", ErrInvalidQuery)
	case len(q) > MaxQueryLen:
		return fmt.Errorf("%w: longer than %d characters", ErrInvalidQuery, MaxQueryLen)
	case !utf8.ValidString(q):
		return fmt.Errorf("%w: the query is not valid UTF-8 text", ErrInvalidQuery)
	}

	switch scanForbidden(q) {
	case forbiddenBackslash:
		return fmt.Errorf("%w: a backslash is allowed only inside a quoted string (for example =~\"a\\\\.b\"); remove it from names", ErrInvalidQuery)
	case forbiddenWith:
		return fmt.Errorf("%w: WITH templates are not supported; write the full expression", ErrInvalidQuery)
	case forbiddenNone:
	}

	return nil
}

// forbidden names what scanForbidden found.
type forbidden int

const (
	forbiddenNone      forbidden = iota
	forbiddenBackslash           // a backslash outside a string literal.
	forbiddenWith                // the identifier "with" outside a string literal or comment.
)

// withKeyword is the only identifier (any case) that makes the parser expand
// templates. A label value or a metric such as "without_x" does not match.
const withKeyword = "with"

// scanForbidden walks q the way metricsql's lexer does and reports the first
// construct the parser must not see. It is built so that this walk and the
// parser cannot disagree on where a string, a comment or an identifier starts:
//
//   - A string starts at a quote (", ' or `) and ends at the next quote of the
//     same kind that no odd run of backslashes escapes: the rule of the parser's
//     scanString, for all three kinds (the parser gives backticks no raw
//     treatment). Inside a string any byte is allowed.
//   - A comment starts at # and ends at the next newline, as in the parser.
//   - Outside strings and comments a backslash is refused. That is the only way
//     the parser reads a quote as part of an identifier (a\" is the identifier
//     a" for it), so once no backslash is left, every quote outside a comment
//     opens a string in both views, and every identifier is a run of letters,
//     digits, "_" and ":" bounded by the same characters. The parser's own
//     escaped spellings of the keyword (w\x69th) need a backslash too.
//
// The only differences left are on the safe side: the parser also accepts "."
// and non-ASCII letters inside identifiers, so this walk may see "with" at the
// edge of a name such as "a.with" and refuse a query the parser would read as
// one name. An unterminated string runs to the end (the parser refuses it).
func scanForbidden(q string) forbidden {
	for i := 0; i < len(q); {
		switch c := q[i]; {
		case c == '"' || c == '\'' || c == '`':
			i = skipString(q, i)
		case c == '#':
			for i < len(q) && q[i] != '\n' {
				i++
			}
		case c == '\\':
			return forbiddenBackslash
		case isIdentByte(c):
			start := i
			for i < len(q) && isIdentByte(q[i]) {
				i++
			}

			if strings.EqualFold(q[start:i], withKeyword) {
				return forbiddenWith
			}
		default:
			i++
		}
	}

	return forbiddenNone
}

// skipString returns the index after the string literal that starts at q[i]. A
// backslash escapes the next byte, in all three quote kinds, as the parser's
// scanString does. An unterminated string runs to the end of q.
func skipString(q string, i int) int {
	quote := q[i]
	i++

	for i < len(q) && q[i] != quote {
		if q[i] == '\\' {
			i++
		}

		i++
	}

	return min(i+1, len(q))
}

func isIdentByte(c byte) bool {
	return c == '_' || c == ':' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// pinSelector drops the caller's own owner_id and app_id matchers (when they are
// exactly the granted equality) and appends the granted ones to every group.
func pinSelector(me *metricsql.MetricExpr, org, id string) error {
	if len(me.LabelFilterss) == 0 {
		me.LabelFilterss = [][]metricsql.LabelFilter{nil}
	}

	for i, group := range me.LabelFilterss {
		kept := make([]metricsql.LabelFilter, 0, len(group)+2) //nolint:mnd // the two pinned matchers.

		for _, f := range group {
			want, pinned := pinnedValue(f.Label, org, id)
			if !pinned {
				kept = append(kept, f)

				continue
			}

			if f.IsNegative || f.IsRegexp || f.Value != want {
				return fmt.Errorf("%w: label %s is fixed by this connection (%s); remove your %s matcher", ErrInvalidQuery, f.Label, "the resource you named", f.Label)
			}
		}

		me.LabelFilterss[i] = append(kept,
			metricsql.LabelFilter{Label: labelOwner, Value: org},
			metricsql.LabelFilter{Label: labelApp, Value: id},
		)
	}

	return nil
}

func pinnedValue(label, org, id string) (string, bool) {
	switch label {
	case labelOwner:
		return org, true
	case labelApp:
		return id, true
	}

	return "", false
}

// verifyScoped parses the text that will be sent and checks that every group of
// every selector carries exactly one owner_id and one app_id equality with the
// granted values. It guards the rewrite against a parser round-trip surprise.
func verifyScoped(scoped, org, id string) error {
	expr, err := metricsql.Parse(scoped)
	if err != nil {
		return fmt.Errorf("%w: the scoped query does not parse again", ErrInvalidQuery)
	}

	var failure error

	metricsql.VisitAll(expr, func(e metricsql.Expr) {
		me, ok := e.(*metricsql.MetricExpr)
		if !ok || failure != nil {
			return
		}

		if len(me.LabelFilterss) == 0 {
			failure = fmt.Errorf("%w: a selector escaped the scope", ErrInvalidQuery)

			return
		}

		for _, group := range me.LabelFilterss {
			if !groupPinned(group, org, id) {
				failure = fmt.Errorf("%w: a selector escaped the scope", ErrInvalidQuery)

				return
			}
		}
	})

	return failure
}

func groupPinned(group []metricsql.LabelFilter, org, id string) bool {
	var owners, apps int

	for _, f := range group {
		want, pinned := pinnedValue(f.Label, org, id)
		if !pinned {
			continue
		}

		if f.IsNegative || f.IsRegexp || f.Value != want {
			return false
		}

		if f.Label == labelOwner {
			owners++
		} else {
			apps++
		}
	}

	return owners == 1 && apps == 1
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[:n]
}
