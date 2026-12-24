package obs

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
)

const (
	// docPath is the operator documentation whose metrics table the test reads.
	docPath = "../../docs/self-hosting.md"
	// docMetricsHeading starts the section holding the metrics table.
	docMetricsHeading = "### Metrics"
)

var (
	backticked = regexp.MustCompile("`([^`]+)`")
	// parenthetical matches an explanation in parentheses, which may hold ":" and ";".
	parenthetical = regexp.MustCompile(`\([^)]*\)`)
	// rowName captures the first cell of a table row: a backticked metric name.
	rowName = regexp.MustCompile("^\\|\\s*`([a-z_]+)`\\s*\\|(.*)\\|\\s*$")
)

// docMetric is one row of the documented metrics table.
type docMetric struct {
	// labels lists the documented label names in order.
	labels []string
	// values holds the documented values of each enumerated label.
	values map[string][]string
}

// parseDocMetrics reads the metrics table of the self-hosting guide. A label
// segment (split on ";") starts with a backticked label name; backticked words
// after a ":" are its values, a segment with no ":" is a free-form label.
func parseDocMetrics(t *testing.T) map[string]docMetric {
	t.Helper()

	raw, err := os.ReadFile(filepath.Clean(docPath))
	if err != nil {
		t.Fatalf("read %s: %v", docPath, err)
	}

	_, section, ok := strings.Cut(string(raw), docMetricsHeading)
	if !ok {
		t.Fatalf("%s has no %q heading", docPath, docMetricsHeading)
	}

	// The table ends at the next heading.
	if end := strings.Index(section, "\n## "); end >= 0 {
		section = section[:end]
	}

	out := map[string]docMetric{}

	for line := range strings.SplitSeq(section, "\n") {
		m := rowName.FindStringSubmatch(line)
		if m == nil {
			continue
		}

		row := docMetric{values: map[string][]string{}}

		for seg := range strings.SplitSeq(parenthetical.ReplaceAllString(m[2], ""), ";") {
			head, tail, hasValues := strings.Cut(seg, ":")

			name := backticked.FindStringSubmatch(head)
			if name == nil {
				continue
			}

			// A segment without ":" after an enumerated label is one more value
			// of it ("`ok`; `invalid` (...)"); before any, it names a free label.
			if !hasValues && len(row.labels) > 0 && len(row.values[row.labels[len(row.labels)-1]]) > 0 {
				last := row.labels[len(row.labels)-1]
				row.values[last] = append(row.values[last], name[1])

				continue
			}

			row.labels = append(row.labels, name[1])

			if !hasValues {
				continue
			}

			for _, v := range backticked.FindAllStringSubmatch(tail, -1) {
				row.values[name[1]] = append(row.values[name[1]], v[1])
			}
		}

		out["clevercloud_mcp_"+m[1]] = row
	}

	return withoutConfigRows(out)
}

// withoutConfigRows drops the config_* rows: those gauges are registered by the
// binary's wiring, not by NewMetrics, and cmd/clevercloud-mcp pins their rows.
func withoutConfigRows(rows map[string]docMetric) map[string]docMetric {
	for name := range rows {
		if strings.HasPrefix(name, "clevercloud_mcp_"+configPrefix) {
			delete(rows, name)
		}
	}

	return rows
}

// TestMetricsDocTableMatchesRegistered keeps docs/self-hosting.md and the
// registry equal: the same metrics, the same label names, and for every label
// whose values this package owns, the same values.
func TestMetricsDocTableMatchesRegistered(t *testing.T) {
	t.Parallel()

	documented := parseDocMetrics(t)
	if len(documented) == 0 {
		t.Fatal("no metric parsed from the documentation")
	}

	reg := prometheus.NewRegistry()
	exerciseDocumented(NewMetrics(reg), documented)

	checkNamesAndLabels(t, documented, registeredLabels(t, reg))
	checkDescribedNames(t, documented, reg)
	checkOwnedValues(t, documented)
	checkAuthValuesListed(t, documented)
}

// registeredLabels gathers reg and returns, per metric name, its sorted label names.
func registeredLabels(t *testing.T, reg *prometheus.Registry) map[string][]string {
	t.Helper()

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	registered := map[string][]string{}

	for _, f := range families {
		var names []string
		for _, l := range f.GetMetric()[0].GetLabel() {
			names = append(names, l.GetName())
		}

		slices.Sort(names)

		registered[f.GetName()] = names
	}

	return registered
}

// fqNameRe reads the fully qualified name out of a metric's description.
var fqNameRe = regexp.MustCompile(`fqName: "([^"]+)"`)

// checkDescribedNames compares the documentation with the metrics the registry
// describes, so one registered but never recorded (an empty vector is not
// gathered) cannot go undocumented.
func checkDescribedNames(t *testing.T, documented map[string]docMetric, reg *prometheus.Registry) {
	t.Helper()

	descs := make(chan *prometheus.Desc)

	go func() {
		reg.Describe(descs)
		close(descs)
	}()

	described := map[string]bool{}

	for d := range descs {
		if m := fqNameRe.FindStringSubmatch(d.String()); m != nil {
			described[m[1]] = true
		}
	}

	if len(described) == 0 {
		t.Fatal("the registry describes no metric: the check proves nothing")
	}

	for name := range described {
		if _, ok := documented[name]; !ok {
			t.Errorf("metric %s is registered but not documented", name)
		}
	}

	for name := range documented {
		if !described[name] {
			t.Errorf("metric %s is documented but not registered", name)
		}
	}
}

// checkNamesAndLabels compares the metric names and label names of the
// documentation with the registry, both ways.
func checkNamesAndLabels(t *testing.T, documented map[string]docMetric, registered map[string][]string) {
	t.Helper()

	for name, labels := range registered {
		doc, ok := documented[name]
		if !ok {
			t.Errorf("metric %s is registered but not documented", name)
			continue
		}

		want := slices.Sorted(slices.Values(doc.labels))
		if !slices.Equal(labels, want) {
			t.Errorf("metric %s labels = %v, documented %v", name, labels, want)
		}
	}

	for name := range documented {
		if _, ok := registered[name]; !ok {
			t.Errorf("metric %s is documented but not registered", name)
		}
	}
}

// checkOwnedValues compares the documented values of the labels this package
// and the tools package own with the code's vocabularies.
func checkOwnedValues(t *testing.T, documented map[string]docMetric) {
	t.Helper()

	wantValues := map[string]map[string][]string{
		"clevercloud_mcp_tool_calls_total":             {labelStatus: ToolStatuses},
		"clevercloud_mcp_upstream_calls_total":         {labelOperation: upstreamOperations(), labelStatus: upstreamStatusClasses()},
		"clevercloud_mcp_rate_limited_total":           {labelKind: RateKinds},
		"clevercloud_mcp_streams_refused_total":        {labelReason: StreamRefusals},
		"clevercloud_mcp_wall_refusals_total":          {labelReason: clever.WallClasses},
		"clevercloud_mcp_addon_lookups_total":          {labelResult: clever.AddonLookupResults},
		"clevercloud_mcp_stats_token_requests_total":   {labelResult: clever.StatsTokenResults},
		"clevercloud_mcp_promql_queries_total":         {labelMode: clever.PromQLModes, labelResult: clever.PromQLResults},
		"clevercloud_mcp_metric_discovery_total":       {labelScope: clever.DiscoveryScopes, labelResult: clever.PromQLResults},
		"clevercloud_mcp_cellar_requests_total":        {labelOperation: cellar.Operations, labelResult: cellar.Results},
		"clevercloud_mcp_cellar_presigned_links_total": {labelMethod: cellar.PresignMethods},
		metricBatchItems:                               {labelResult: BatchResults},
		"clevercloud_mcp_health_checks_total":          {labelResult: HealthResults},
		"clevercloud_mcp_sign_ins_total":               {labelResult: SignInResults},
		"clevercloud_mcp_selections_total":             {labelResult: SelectionResults},
		metricGrantSwitches:                            {labelSwitch: GrantSwitches},
		"clevercloud_mcp_db_queries_total":             {labelEngine: DBEngines, labelMode: DBModes, labelResult: DBResults},
		"clevercloud_mcp_db_query_duration_seconds":    {labelEngine: DBEngines},
		"clevercloud_mcp_db_refused_total":             {labelEngine: DBEngines, labelReason: DBRefusals},
		"clevercloud_mcp_db_tls_relaxed_total":         {labelEngine: DBEngines, labelRelaxation: DBRelaxations},
		"clevercloud_mcp_active_users":                 {labelWindow: ActiveWindows},
		"clevercloud_mcp_mcp_clients":                  {labelSource: ClientSources},
		"clevercloud_mcp_job_runs_total":               {labelJob: JobNames, labelResult: JobResults},
		"clevercloud_mcp_purged_total":                 {labelKind: PurgeKinds},
		"clevercloud_mcp_oauth_grants_total":           {labelKind: {mcpauth.GrantAuthorizationCode, mcpauth.GrantRefreshToken}},
	}

	for name, byLabel := range wantValues {
		for label, want := range byLabel {
			got := slices.Sorted(slices.Values(documented[name].values[label]))
			if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
				t.Errorf("%s label %s documents %v, code has %v", name, label, got, want)
			}
		}
	}
}

// checkAuthValuesListed requires some documented values for the authorization
// server's metrics, whose label values are its own and unexported.
func checkAuthValuesListed(t *testing.T, documented map[string]docMetric) {
	t.Helper()

	for _, name := range []string{
		"clevercloud_mcp_oauth_client_auth_total",
		"clevercloud_mcp_oauth_key_set_fetches_total",
		"clevercloud_mcp_oauth_documents_refused_total",
	} {
		if len(documented[name].labels) != 1 || len(documented[name].values[documented[name].labels[0]]) == 0 {
			t.Errorf("%s documents no label values", name)
		}
	}
}

// exerciseDocumented records every documented label value, so each metric
// appears in the registry with the labels the code gives it.
func exerciseDocumented(m *Metrics, documented map[string]docMetric) {
	for _, status := range ToolStatuses {
		m.ToolCall("some_tool", status, time.Millisecond)
	}

	for _, op := range upstreamOperations() {
		m.UpstreamCall(op, 200, time.Millisecond)
	}

	for _, kind := range RateKinds {
		m.RateLimited(kind)
	}

	m.RequestStarted()
	m.RequestFinished()
	m.RequestRefused()
	m.SetMaxInFlight(1)
	m.BatchRefused()
	m.StreamStarted()
	m.StreamFinished()
	m.StreamExpired()

	for _, reason := range StreamRefusals {
		m.StreamRefused(reason)
	}

	exerciseFeatures(m, documented)

	m.Grant(mcpauth.GrantAuthorizationCode)

	auth := m.Auth()

	for _, v := range documented["clevercloud_mcp_oauth_client_auth_total"].values["result"] {
		auth.ClientAuth(v)
	}

	for _, v := range documented["clevercloud_mcp_oauth_key_set_fetches_total"].values["result"] {
		auth.KeySetFetch(v)
	}

	for _, v := range documented["clevercloud_mcp_oauth_documents_refused_total"].values["reason"] {
		auth.DocumentRefused(v)
	}
}

// upstreamOperations lists the values of the operation label: every allowlisted
// operation, then operationOther.
func upstreamOperations() []string {
	ops := []string{operationOther}
	for _, op := range clever.Operations {
		ops = append(ops, op.Name)
	}

	return ops
}

// upstreamStatusClasses lists the values of the upstream status label.
func upstreamStatusClasses() []string {
	return []string{statusClass2xx, statusClass3xx, statusClass4xx, statusClass5xx, statusClassOther, statusClassNone}
}
