package tools

import (
	"maps"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
)

const (
	// costCatalog: XS 0.01 EUR/h (7.30 a month), S 0.2 (146), XXL 1.0 (730), all available.
	costCatalog = `[{"name":"XS","cpus":1,"mem":1024,"price":0.01,"available":true},{"name":"S","cpus":2,"mem":2048,"price":0.2,"available":true},{"name":"XXL","cpus":16,"mem":16384,"price":1,"available":true}]`
	// noXSCatalog has no XS: the fake's applications run XS, so their current price is unknown.
	noXSCatalog = `[{"name":"S","cpus":2,"mem":2048,"price":0.2,"available":true},{"name":"XXL","cpus":16,"mem":16384,"price":1,"available":true}]`

	sizeXXL             = "XXL"
	opUpdateApplication = "update_application"
	// exploitEstimate is 1.0 EUR/h * 730 h * 40 instances.
	exploitEstimate = 29200.0
)

func costHarness(t *testing.T, catalog string) *harness {
	t.Helper()

	return newBatchHarness(t, toolScale, withFake(clevertest.WithBody(flavorsURL, catalog)))
}

func scaleError(t *testing.T, out obj, i int) string {
	t.Helper()

	r := resultsOf(t, out)[i]
	if r[keyStatus] != statusItemError {
		t.Fatalf("result %d = %v, want an error", i, r)
	}

	return asString(r[keyError])
}

// The exploit: 40 instances of the dearest size with no acceptance must not be sent.
func TestScale_CostGuardRefusesTheExploit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		extra    obj
		wantSent bool
	}{
		{"no acceptance", nil, false},
		{"acceptance below the estimate", obj{argAccept: 100.0}, false},
		{"acceptance of the estimate", obj{argAccept: exploitEstimate}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := costHarness(t, costCatalog)

			var out obj

			in := obj{argMinInst: 40, argMaxInst: 40, argMinFlavor: sizeXXL, argMaxFlavor: sizeXXL}
			maps.Copy(in, tc.extra)

			h.ok(toolScale, items(scaleOne(in)), &out)

			if sent := len(fakeOps(h, opUpdateApplication)) == 1; sent != tc.wantSent {
				t.Fatalf("PUT sent = %v, want %v; out %v", sent, tc.wantSent, out)
			}

			if !tc.wantSent {
				if msg := scaleError(t, out, 0); !strings.Contains(msg, argAccept) || !strings.Contains(msg, formatEUR(exploitEstimate)) {
					t.Errorf("error = %q, want the estimate and accept_monthly_cost_eur", msg)
				}
			}
		})
	}
}

// Only max_instances is sent: the estimate uses the flavors the application already has.
func TestScale_CostGuardEstimatesTheMergedLimits(t *testing.T) {
	t.Parallel()

	h := costHarness(t, costCatalog)

	var out obj

	// Put the application on XXL at one instance (730 EUR a month), accepted.
	h.ok(toolScale, items(scaleOne(obj{argMinFlavor: sizeXXL, argMaxFlavor: sizeXXL, argAccept: 730.0})), &out)

	if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemOK {
		t.Fatalf("setup result = %v", r)
	}

	// Two instances send no flavor, yet cost 1460 with the XXL it runs.
	h.ok(toolScale, items(scaleOne(obj{argMaxInst: 2})), &out)

	if msg := scaleError(t, out, 0); !strings.Contains(msg, "1460.00") {
		t.Errorf("error = %q, want the merged estimate 1460.00", msg)
	}

	if n := len(fakeOps(h, opUpdateApplication)); n != 1 {
		t.Errorf("%d PUTs, want only the setup one", n)
	}
}

// A change that does not raise the estimate is never refused, even above the threshold.
func TestScale_CostGuardLetsScalingDownThrough(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   obj
	}{
		{"fewer instances", obj{argMinInst: 1, argMaxInst: 2}},
		{"smaller size", obj{argMinFlavor: "S", argMaxFlavor: "S"}},
		{"same estimate", obj{argMinInst: 1}},
		{"cheaper and fewer", obj{argMaxInst: 1, argMinInst: 1, argMaxFlavor: "S", argMinFlavor: "XS"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := costHarness(t, costCatalog)

			var out obj

			// Start from 3 instances of XXL, 2190 EUR a month, accepted.
			h.ok(toolScale, items(scaleOne(obj{argMinInst: 3, argMaxInst: 3, argMinFlavor: sizeXXL, argMaxFlavor: sizeXXL, argAccept: 2190.0})), &out)

			if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemOK {
				t.Fatalf("setup result = %v", r)
			}

			h.ok(toolScale, items(scaleOne(tc.in)), &out)

			if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemOK {
				t.Errorf("result = %v, want ok without acceptance", r)
			}
		})
	}
}

func TestScale_CostGuardUnknownPriceRefuses(t *testing.T) {
	t.Parallel()

	// The application runs XS, which this catalog does not list: raising it cannot be priced.
	h := costHarness(t, noXSCatalog)

	var out obj

	h.ok(toolScale, items(scaleOne(obj{argMaxInst: 5})), &out)

	if msg := scaleError(t, out, 0); !strings.Contains(msg, "could not be found") {
		t.Errorf("error = %q, want the unknown price refusal", msg)
	}

	if n := len(fakeOps(h, opUpdateApplication)); n != 0 {
		t.Errorf("%d PUTs, want none", n)
	}
}

func TestScale_MinFlavorAboveMaxFlavorRefuses(t *testing.T) {
	t.Parallel()

	h := costHarness(t, costCatalog)

	var out obj

	h.ok(toolScale, items(scaleOne(obj{argMinFlavor: sizeXXL, argMaxFlavor: "S"})), &out)

	if msg := scaleError(t, out, 0); !strings.Contains(msg, "min_flavor") || !strings.Contains(msg, "example:") {
		t.Errorf("error = %q, want the min above max refusal with an example", msg)
	}

	if n := len(fakeOps(h, opUpdateApplication)); n != 0 {
		t.Errorf("%d PUTs, want none", n)
	}
}

func TestScale_CostGuardBatchReportsEachItem(t *testing.T) {
	t.Parallel()

	h := costHarness(t, costCatalog)

	var out obj

	h.ok(toolScale, items(
		scaleOne(obj{argMinInst: 40, argMaxInst: 40, argMaxFlavor: sizeXXL}),
		obj{argOrg: orgA, argApp: appThree, argMaxInst: 2, argMaxFlavor: "XS"},
	), &out)

	results := resultsOf(t, out)
	if len(results) != 2 || results[0][keyStatus] != statusItemError || results[1][keyStatus] != statusItemOK {
		t.Fatalf("results = %v, want item 0 refused and item 1 scaled", results)
	}

	if n := len(fakeOps(h, opUpdateApplication)); n != 1 {
		t.Errorf("%d PUTs, want 1", n)
	}
}
