package obs

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func TestRegisterConfig(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	RegisterConfig(reg, []Setting{
		{Name: "rate_limit_reads_per_minute", Help: "Reads per minute.", Value: 120},
		{Name: "dcr_enabled", Help: "DCR switch.", Value: Flag(true)},
		{Name: "read_only", Help: "Read-only switch.", Value: Flag(false)},
	})

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	got := map[string]float64{}

	for _, f := range families {
		if len(f.GetMetric()) != 1 || len(f.GetMetric()[0].GetLabel()) != 0 {
			t.Errorf("%s: want one unlabeled sample", f.GetName())
			continue
		}

		got[f.GetName()] = f.GetMetric()[0].GetGauge().GetValue()
	}

	want := map[string]float64{
		"clevercloud_mcp_" + "config_rate_limit_reads_per_minute": 120,
		"clevercloud_mcp_" + "config_dcr_enabled":                 1,
		"clevercloud_mcp_" + "config_read_only":                   0,
	}

	if len(got) != len(want) {
		t.Fatalf("gauges = %v, want %v", got, want)
	}

	for name, v := range want {
		if got[name] != v {
			t.Errorf("%s = %v, want %v", name, got[name], v)
		}
	}
}

func TestRegisterConfig_DuplicateNamePanics(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Error("a duplicate setting name did not panic")
		}
	}()

	RegisterConfig(prometheus.NewRegistry(), []Setting{{Name: "a", Help: "h"}, {Name: "a", Help: "h"}})
}
