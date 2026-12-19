package clever

import (
	"errors"
	"strings"
	"testing"

	"github.com/VictoriaMetrics/metricsql"
)

// verifyScoped is the second layer behind pinSelector: it must refuse on its
// own any text whose selectors are not all pinned, so a rewrite bug cannot hide
// behind the first layer.
func TestVerifyScoped(t *testing.T) {
	t.Parallel()

	const (
		org = "orga_a"
		id  = "app_1"
	)

	cases := []struct {
		name   string
		scoped string
		ok     bool
	}{
		{"pinned", `cpu{owner_id="orga_a",app_id="app_1"}`, true},
		{"pinned in every operand", `cpu{owner_id="orga_a",app_id="app_1"} + mem{app_id="app_1",owner_id="orga_a"}`, true},
		{"no matcher", "cpu", false},
		{"no app", `cpu{owner_id="orga_a"}`, false},
		{"no owner", `cpu{app_id="app_1"}`, false},
		{"foreign app", `cpu{owner_id="orga_a",app_id="app_2"}`, false},
		{"foreign owner", `cpu{owner_id="orga_b",app_id="app_1"}`, false},
		{"regexp app", `cpu{owner_id="orga_a",app_id=~"app_1"}`, false},
		{"negated app", `cpu{owner_id="orga_a",app_id!="app_2"}`, false},
		{"second operand unpinned", `cpu{owner_id="orga_a",app_id="app_1"} + mem`, false},
		{"second or group unpinned", `{__name__="cpu",owner_id="orga_a",app_id="app_1" or __name__="mem"}`, false},
		{"unparseable", `cpu{`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := verifyScoped(tc.scoped, org, id)
			if tc.ok && err != nil {
				t.Errorf("verifyScoped(%q) = %v, want nil", tc.scoped, err)
			}

			if !tc.ok && !errors.Is(err, ErrInvalidQuery) {
				t.Errorf("verifyScoped(%q) = %v, want ErrInvalidQuery", tc.scoped, err)
			}
		})
	}
}

// checkParsedSize is the second layer behind scanForbidden: whatever the parser
// expanded, an expression whose text exceeds maxParsedLen is refused, so a
// template the first layer missed cannot reach the rewrite.
func TestCheckParsedSize(t *testing.T) {
	t.Parallel()

	small, err := metricsql.Parse(strings.Repeat("cpu + ", 100) + "cpu")
	if err != nil {
		t.Fatal(err)
	}

	if err := checkParsedSize(small); err != nil {
		t.Errorf("small expression refused: %v", err)
	}

	// 3000 selectors of 4 bytes plus operators: well over the cap once serialized.
	big, err := metricsql.Parse(strings.Repeat("cpu_usage_percent + ", maxParsedLen/10) + "cpu")
	if err != nil {
		t.Fatal(err)
	}

	if err := checkParsedSize(big); !errors.Is(err, ErrInvalidQuery) {
		t.Errorf("big expression: err = %v, want ErrInvalidQuery", err)
	}
}
