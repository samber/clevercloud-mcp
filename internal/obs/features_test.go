package obs

import (
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	metricBatchItems    = "clevercloud_mcp_batch_items_total"
	metricGrantSwitches = "clevercloud_mcp_grant_switches_total"
)

// exerciseFeatures records every documented label value of the feature
// metrics, so each appears in the registry with the labels the code gives it.
func exerciseFeatures(m *Metrics, documented map[string]docMetric) {
	for _, class := range clever.WallClasses {
		m.WallRefused(class)
	}

	for _, r := range clever.AddonLookupResults {
		m.AddonLookup(r)
	}

	for _, r := range clever.StatsTokenResults {
		m.StatsToken(r)
	}

	exerciseHealth(m)

	for _, mode := range clever.PromQLModes {
		for _, r := range clever.PromQLResults {
			m.PromQLQuery(mode, r)
		}
	}

	exerciseDiscovery(m)
	exerciseDatabases(m)

	exerciseCellar(m)

	m.ToolStart()
	m.ToolEnd()
	m.BatchItems("some_tool", 1, 1, 1)
	m.LogReadStart()
	m.LogReadEnd()
	m.LogReadRefused()
	m.LogLinesSkipped(1)
	m.SetMemoryStores(1, 1)

	for _, r := range SignInResults {
		m.SignIn(r)
	}

	for _, r := range SelectionResults {
		m.Selection(r)
	}

	saved := documented["clevercloud_mcp_grants_saved_total"].values
	for _, access := range saved["access"] {
		for _, orgs := range saved["orgs"] {
			for _, resources := range saved["resources"] {
				m.GrantSaved(access, orgs, resources, GrantSwitches...)
			}
		}
	}

	m.Census(store.Census{Users: 1, Connections: 1, ClientsCIMD: 1, ClientsDCR: 1, ActiveHour: 1, ActiveDay: 1})

	for _, job := range JobNames {
		m.JobRun(job, nil)
		m.JobRun(job, errors.New("failed"))
	}

	for _, kind := range PurgeKinds {
		m.Purged(kind, 1)
	}
}

// exerciseDatabases records every documented label value of the database metrics.
func exerciseDatabases(m *Metrics) {
	for _, engine := range DBEngines {
		for _, mode := range DBModes {
			for _, result := range DBResults {
				m.DBQuery(engine, mode, result, time.Millisecond)
			}
		}

		for _, reason := range DBRefusals {
			m.DBRefused(engine, reason)
		}

		for _, relaxation := range DBRelaxations {
			m.DBTLSRelaxed(engine, relaxation)
		}
	}

	m.DBConnectionStart()
	m.DBConnectionEnd()
	m.GrantSaved("read", "all", "all", DatabaseSwitches...)
}

// sample returns the value of the series of name whose labels equal want.
func sample(t *testing.T, reg *prometheus.Registry, name string, want map[string]string) float64 {
	t.Helper()

	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range families {
		if f.GetName() != name {
			continue
		}

		for _, metric := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range metric.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}

			if maps.Equal(labels, want) {
				if g := metric.GetGauge(); g != nil {
					return g.GetValue()
				}

				return metric.GetCounter().GetValue()
			}
		}
	}

	t.Fatalf("series %s%v not found", name, want)

	return 0
}

func TestFeatureMetrics_Record(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)

	m.WallRefused("read_only")
	m.WallRefused("read_only")
	m.BatchItems("restart_applications", 3, 1, 2)
	m.GrantSaved("write", "only", "all", SwitchMetrics, SwitchDelete)
	m.Census(store.Census{Users: 7, Connections: 9, ClientsCIMD: 3, ClientsDCR: 4, ActiveHour: 2, ActiveDay: 5})
	m.JobRun(JobPurge, errors.New("failed"))
	m.Purged(PurgedUsers, 3)
	m.Purged(PurgedClients, 0)
	m.SetMemoryStores(4, 6)
	m.LogLinesSkipped(0)
	m.LogLinesSkipped(2)

	checks := []struct {
		name   string
		labels map[string]string
		want   float64
	}{
		{"clevercloud_mcp_wall_refusals_total", map[string]string{"reason": "read_only"}, 2},
		{metricBatchItems, map[string]string{labelTool: "restart_applications", labelResult: "ok"}, 3},
		{metricBatchItems, map[string]string{labelTool: "restart_applications", labelResult: "failed"}, 1},
		{metricBatchItems, map[string]string{labelTool: "restart_applications", labelResult: "remaining"}, 2},
		{"clevercloud_mcp_grants_saved_total", map[string]string{"access": "write", "orgs": "only", "resources": "all"}, 1},
		{metricGrantSwitches, map[string]string{labelSwitch: "metrics"}, 1},
		{metricGrantSwitches, map[string]string{labelSwitch: "delete"}, 1},
		{"clevercloud_mcp_connected_users", map[string]string{}, 7},
		{"clevercloud_mcp_connections", map[string]string{}, 9},
		{"clevercloud_mcp_mcp_clients", map[string]string{"source": "cimd"}, 3},
		{"clevercloud_mcp_mcp_clients", map[string]string{"source": "dcr"}, 4},
		{"clevercloud_mcp_active_users", map[string]string{"window": "1h"}, 2},
		{"clevercloud_mcp_active_users", map[string]string{"window": "24h"}, 5},
		{"clevercloud_mcp_job_runs_total", map[string]string{"job": "purge", "result": "error"}, 1},
		{"clevercloud_mcp_purged_total", map[string]string{"kind": "users"}, 3},
		{"clevercloud_mcp_scrub_cache_entries", map[string]string{}, 4},
		{"clevercloud_mcp_retired_secret_values", map[string]string{}, 6},
		{"clevercloud_mcp_log_lines_skipped_total", map[string]string{}, 2},
	}

	for _, c := range checks {
		if got := sample(t, reg, c.name, c.labels); got != c.want {
			t.Errorf("%s%v = %v, want %v", c.name, c.labels, got, c.want)
		}
	}
}

// A switch that is off creates no series, and a zero purge records nothing.
func TestFeatureMetrics_OffSwitchAndZeroPurgeRecordNothing(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)

	m.GrantSaved("read", "all", "all")
	m.Purged(PurgedGrants, 0)
	m.Purged(PurgedGrants, -1)

	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range families {
		if f.GetName() == "clevercloud_mcp_grant_switches_total" || f.GetName() == "clevercloud_mcp_purged_total" {
			t.Errorf("%s has series: %v", f.GetName(), f.GetMetric())
		}
	}
}

// exerciseHealth records every value of the health result label.
func exerciseHealth(m *Metrics) {
	for _, r := range HealthResults {
		m.HealthCheck(r)
	}
}

// exerciseDiscovery records every scope and result of a metric name listing.
func exerciseCellar(m *Metrics) {
	for _, op := range cellar.Operations {
		for _, r := range cellar.Results {
			m.Request(op, r)
		}
	}

	for _, method := range cellar.PresignMethods {
		m.Presigned(method)
	}
}

func exerciseDiscovery(m *Metrics) {
	for _, scope := range clever.DiscoveryScopes {
		for _, r := range clever.PromQLResults {
			m.MetricsDiscovery(scope, r)
		}
	}
}

// A nil *Metrics drops every event: metrics stay optional for callers.
func TestFeatureMetrics_NilIsNoop(t *testing.T) {
	t.Parallel()

	var m *Metrics

	m.WallRefused("x")
	m.AddonLookup("x")
	m.HealthCheck("x")
	m.StatsToken("x")
	m.PromQLQuery("x", "x")
	m.MetricsDiscovery("x", "x")
	m.Request("x", "x")
	m.Presigned("x")
	m.ToolStart()
	m.ToolEnd()
	m.BatchItems("t", 1, 1, 1)
	m.LogReadStart()
	m.LogReadEnd()
	m.LogReadRefused()
	m.LogLinesSkipped(1)
	m.SetMemoryStores(1, 1)
	m.SignIn("x")
	m.Selection("x")
	m.GrantSaved("a", "b", "c", GrantSwitches...)
	m.Census(store.Census{Users: 1, Connections: 1, ClientsCIMD: 1, ClientsDCR: 1, ActiveHour: 1, ActiveDay: 1})
	m.JobRun("x", nil)
	m.Purged("x", 1)
}
