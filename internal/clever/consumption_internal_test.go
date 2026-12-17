package clever

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

func TestConsumptionScript_IsOneFixedShape(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)

	got, err := consumptionScript("tok-EN_123=", testOrgID, from, to, macroAppConsumption)
	if err != nil {
		t.Fatal(err)
	}

	want := "'tok-EN_123=' '" + testOrgID + "' '2026-01-01T00:00:00Z' '2026-01-02T00:00:00Z' @clevercloud/app_consumption"
	if got != want {
		t.Fatalf("script = %q, want %q", got, want)
	}
}

// Every value that reaches the script is validated: none may close a string or
// add a statement.
func TestConsumptionScript_RefusesInjection(t *testing.T) {
	t.Parallel()

	from := time.Now()
	to := from.Add(time.Hour)

	tests := map[string][2]string{
		"quote in token":      {"abc'def12345", testOrgID},
		"space in token":      {"abc def12345", testOrgID},
		"newline in token":    {"abcdef12345\nDROP", testOrgID},
		"backslash in token":  {`abc\def12345`, testOrgID},
		"short token":         {"abc", testOrgID},
		"empty token":         {"", testOrgID},
		"quote in org":        {"abcdef12345", testOrgID + "'"},
		"statement in org":    {"abcdef12345", testOrgID + "' 'x' @evil"},
		"empty org":           {"abcdef12345", ""},
		"token far too large": {strings.Repeat("a", 5000), testOrgID},
	}

	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := consumptionScript(in[0], in[1], from, to, macroAppConsumption); !errors.Is(err, grants.ErrInvalidRequest) {
				t.Fatalf("err = %v, want ErrInvalidRequest", err)
			}
		})
	}
}

func TestParseConsumption(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    map[string]float64
		wantErr bool
	}{
		{"wrapped stack", `[[{"res_1": 3600, "res_2": 12.5}]]`, map[string]float64{"res_1": 3600, "res_2": 12.5}, false},
		{"plain object", `{"res_1": 10}`, map[string]float64{"res_1": 10}, false},
		{"empty stack", `[]`, map[string]float64{}, false},
		{"null", `null`, map[string]float64{}, false},
		{"two maps add up", `[{"res_1": 1}, {"res_1": 2}]`, map[string]float64{"res_1": 3}, false},
		{"negative", `[{"res_1": -1}]`, nil, true},
		{"string value", `[{"res_1": "12"}]`, nil, true},
		{"nested too deep", `[[[[[[{"res_1": 1}]]]]]]`, nil, true},
		{"not json", `not json`, nil, true},
		{"empty body", ``, nil, true},
		{"bare number", `12`, nil, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseConsumption([]byte(tc.raw))
			if tc.wantErr {
				if ce, ok := errors.AsType[*Error](err); !ok || ce.Kind != KindMalformed {
					t.Fatalf("err = %v, want a malformed error", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}

			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestValidWindow(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name string
		to   time.Time
		want bool
	}{
		{"one day", from.Add(24 * time.Hour), true},
		{"exactly the maximum", from.Add(MaxConsumptionRange), true},
		{"one second over the maximum", from.Add(MaxConsumptionRange + time.Second), false},
		{"exactly the minimum", from.Add(minConsumptionRange), true},
		{"under the minimum", from.Add(minConsumptionRange - time.Second), false},
		{"empty", from, false},
		{"reversed", from.Add(-time.Hour), false},
	}

	for _, tc := range tests {
		if got := validWindow(from, tc.to); got != tc.want {
			t.Errorf("%s: validWindow = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A kind other than an application or an add-on has no macro: an organisation-wide
// consumption read is not offered.
func TestConsumptionMacro(t *testing.T) {
	t.Parallel()

	if m, ok := consumptionMacro(grants.KindApp); !ok || m != macroAppConsumption {
		t.Fatalf("app macro = %q, %v", m, ok)
	}

	if m, ok := consumptionMacro(grants.KindAddon); !ok || m != macroAddonConsumption {
		t.Fatalf("add-on macro = %q, %v", m, ok)
	}

	if _, ok := consumptionMacro(grants.KindOrg); ok {
		t.Fatal("an organisation has no consumption macro")
	}
}
