package tools

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// seriesValue returns the value of the gauge or counter name in reg whose
// labels equal labels, and whether the series exists. metricValue reads
// counters only and answers 0 for a missing series: a gauge that must read 0
// needs to be told apart from one that was never set.
func seriesValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) (float64, bool) {
	t.Helper()

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	for _, f := range families {
		if f.GetName() != name {
			continue
		}

	next:
		for _, metric := range f.GetMetric() {
			if len(metric.GetLabel()) != len(labels) {
				continue
			}

			for _, l := range metric.GetLabel() {
				if labels[l.GetName()] != l.GetValue() {
					continue next
				}
			}

			if g := metric.GetGauge(); g != nil {
				return g.GetValue(), true
			}

			return metric.GetCounter().GetValue(), true
		}
	}

	return 0, false
}

func wantSeries(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string, want float64) {
	t.Helper()

	got, ok := seriesValue(t, reg, name, labels)
	if !ok {
		t.Errorf("series %s%v does not exist", name, labels)
		return
	}

	if got != want {
		t.Errorf("%s%v = %v, want %v", name, labels, got, want)
	}
}

// Label names of the batch metric.
const (
	batchToolLabel   = "tool"
	batchResultLabel = "result"
)

func TestFeatureMetrics_BatchItemsAndToolsInFlight(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolRestart)

	h.ok(toolRestart, items(item(orgA, appOne)), nil)

	const prefix = "clevercloud_mcp_"

	wantSeries(t, h.reg, prefix+"batch_items_total", map[string]string{batchToolLabel: toolRestart, batchResultLabel: "ok"}, 1)
	wantSeries(t, h.reg, prefix+"batch_items_total", map[string]string{batchToolLabel: toolRestart, batchResultLabel: "failed"}, 0)
	wantSeries(t, h.reg, prefix+"batch_items_total", map[string]string{batchToolLabel: toolRestart, batchResultLabel: "remaining"}, 0)
	// The call ended: the gauge came back to zero (and exists, so it was raised).
	wantSeries(t, h.reg, prefix+"tool_calls_in_flight", map[string]string{}, 0)
}

func TestFeatureMetrics_BatchFailedItemsAreCounted(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolRestart)

	// An application the fixture does not hold: the item fails, the call returns.
	var out obj

	h.ok(toolRestart, items(item(orgA, appOne), item(orgA, "app_missing")), &out)

	const prefix = "clevercloud_mcp_"

	wantSeries(t, h.reg, prefix+"batch_items_total", map[string]string{batchToolLabel: toolRestart, batchResultLabel: "ok"}, 1)
	wantSeries(t, h.reg, prefix+"batch_items_total", map[string]string{batchToolLabel: toolRestart, batchResultLabel: "failed"}, 1)
}

func TestFeatureMetrics_LogGate(t *testing.T) {
	t.Parallel()

	wait := &fakeWait{expire: true}
	gate := newLogGate(1, wait.after)
	h := newHarness(t, withOnlyTools(toolGetLogs), withFixture(logsFixture([]string{linePlain}, nil)), withLogGate(gate))

	const prefix = "clevercloud_mcp_"

	// The one slot is taken elsewhere: the call is refused and counted.
	release, err := gate.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	h.failText(toolGetLogs, logArgs(nil))
	wantSeries(t, h.reg, prefix+"log_reads_refused_total", map[string]string{}, 1)

	// The slot freed: the call runs, holds the slot, and gives it back.
	release()
	h.ok(toolGetLogs, logArgs(nil), nil)

	wantSeries(t, h.reg, prefix+"log_reads_refused_total", map[string]string{}, 1)
	wantSeries(t, h.reg, prefix+"log_reads_in_flight", map[string]string{}, 0)
}
