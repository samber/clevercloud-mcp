package cleverauth_test

import (
	"maps"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	metricPrefix = "clevercloud_mcp_"
	// resultLabel is the label that names the outcome in the sign-in metrics.
	resultLabel = "result"
)

// counterValue returns the counter name of reg whose labels equal want, 0 when
// the series does not exist.
func counterValue(t *testing.T, reg *prometheus.Registry, name string, want map[string]string) float64 {
	t.Helper()

	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range families {
		if f.GetName() != metricPrefix+name {
			continue
		}

		for _, metric := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range metric.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}

			if maps.Equal(labels, want) {
				return metric.GetCounter().GetValue()
			}
		}
	}

	return 0
}

func TestObserver_SavedSelectionIsCounted(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, choice{
		access: accessWrite, orgMode: modeAll, resourceMode: modeAll, metrics: true,
	}.mutate()))

	for _, c := range []struct {
		name   string
		labels map[string]string
		want   float64
	}{
		{"sign_ins_total", map[string]string{resultLabel: "ok"}, 1},
		{"selections_total", map[string]string{resultLabel: "saved"}, 1},
		{"selections_total", map[string]string{resultLabel: "rerendered"}, 0},
		{"grants_saved_total", map[string]string{"access": "write", "orgs": "all", "resources": "all"}, 1},
		{"grant_switches_total", map[string]string{"switch": "metrics"}, 1},
		{"grant_switches_total", map[string]string{"switch": "billing"}, 0},
	} {
		if got := counterValue(t, e.reg, c.name, c.labels); got != c.want {
			t.Errorf("%s%v = %v, want %v", c.name, c.labels, got, c.want)
		}
	}
}

func TestObserver_RefusedSelectionIsCountedAndSavesNothing(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	// "Only these" with nothing ticked: the page comes back with a message.
	wantPage(t, e.submitted(clientA, choice{orgMode: modeOnly}.mutate()), 400, msgEmptySelection)

	if got := counterValue(t, e.reg, "selections_total", map[string]string{resultLabel: "rerendered"}); got != 1 {
		t.Errorf("rerendered selections = %v, want 1", got)
	}

	for _, result := range []string{"saved", "failed", "refused", "invalid"} {
		if got := counterValue(t, e.reg, "selections_total", map[string]string{resultLabel: result}); got != 0 {
			t.Errorf("%s selections = %v, want 0", result, got)
		}
	}

	if got := counterValue(t, e.reg, "grants_saved_total", map[string]string{"access": "read", "orgs": "only", "resources": "all"}); got != 0 {
		t.Errorf("a refused selection counted a saved connection: %v", got)
	}
}
