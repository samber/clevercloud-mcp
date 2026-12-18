package obs

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/store"
)

// Label names of the feature metrics. Like every label here, none carries a
// user, client, organisation or resource identifier.
const (
	labelJob       = "job"
	labelWindow    = "window"
	labelSwitch    = "switch"
	labelAccess    = "access"
	labelOrgs      = "orgs"
	labelResources = "resources"
)

// Values of the result label of batch_items_total: an item that succeeded, one
// that failed, and one the call ran out of time before (returned in remaining).
const (
	BatchItemOK        = "ok"
	BatchItemFailed    = "failed"
	BatchItemRemaining = "remaining"
)

// BatchResults lists the values of the result label of batch_items_total.
var BatchResults = []string{BatchItemOK, BatchItemFailed, BatchItemRemaining}

// Values of the result label of sign_ins_total: the selection page was shown
// (ok), the user denied access on Clever Cloud (denied), the callback did not
// match a sign-in (not_completed), Clever Cloud failed (clever_failed), the
// token lacks a right (missing_rights), or this server failed (failed).
const (
	SignInOK            = "ok"
	SignInDenied        = "denied"
	SignInNotCompleted  = "not_completed"
	SignInCleverFailed  = "clever_failed"
	SignInMissingRights = "missing_rights"
	SignInFailed        = "failed"
)

// SignInResults lists the values of the result label of sign_ins_total.
var SignInResults = []string{
	SignInOK, SignInDenied, SignInNotCompleted, SignInCleverFailed, SignInMissingRights, SignInFailed,
}

// Values of the result label of selections_total: the connection was saved,
// the page came back with a message to fix, the session or the form was refused
// or malformed, or this server failed.
const (
	SelectionSaved      = "saved"
	SelectionRerendered = "rerendered"
	SelectionRefused    = "refused"
	SelectionInvalid    = "invalid"
	SelectionFailed     = "failed"
)

// SelectionResults lists the values of the result label of selections_total.
var SelectionResults = []string{
	SelectionSaved, SelectionRerendered, SelectionRefused, SelectionInvalid, SelectionFailed,
}

// Values of the window label of active_users: how recently a user's last call
// came in.
const (
	ActiveHour = "1h"
	ActiveDay  = "24h"
)

// ActiveWindows lists the values of the window label of active_users.
var ActiveWindows = []string{ActiveHour, ActiveDay}

// Values of the job label of job_runs_total, one per background job.
const (
	JobFlushLastSeen = "flush_last_seen"
	JobCleanup       = "cleanup"
	JobPurge         = "purge"
	JobCensus        = "census"
)

// JobNames lists the values of the job label of job_runs_total.
var JobNames = []string{JobFlushLastSeen, JobCleanup, JobPurge, JobCensus}

// Values of the result label of job_runs_total.
const (
	JobOK    = "ok"
	JobError = "error"
)

// JobResults lists the values of the result label of job_runs_total.
var JobResults = []string{JobOK, JobError}

// Values of the kind label of purged_total: what the daily purge deleted.
const (
	PurgedUsers   = "users"
	PurgedClients = "clients"
	PurgedGrants  = "grants"
)

// PurgeKinds lists the values of the kind label of purged_total.
var PurgeKinds = []string{PurgedUsers, PurgedClients, PurgedGrants}

// Values of the switch label of grant_switches_total: the optional access a
// saved selection turned on.
const (
	SwitchMetrics = "metrics"
	SwitchBilling = "billing"
	SwitchDelete  = "delete"
	// The three switches of the Cellar (S3) block of the selection page.
	SwitchS3List  = "s3_list"
	SwitchS3Get   = "s3_get"
	SwitchS3Write = "s3_write"
)

// GrantSwitches lists the values of the switch label of grant_switches_total.
var GrantSwitches = append([]string{SwitchMetrics, SwitchBilling, SwitchDelete, SwitchS3List, SwitchS3Get, SwitchS3Write}, DatabaseSwitches...)

// Values of the result label of health_checks_total: the database probe's
// state (ok, locked, timeout, error) or unauthorized for a request without the
// health credentials. The web package owns the strings; the command's tests
// keep them equal to this list.
const (
	HealthOK           = "ok"
	HealthLocked       = "locked"
	HealthTimeout      = "timeout"
	HealthError        = "error"
	HealthUnauthorized = "unauthorized"
)

// HealthResults lists the values of the result label of health_checks_total.
var HealthResults = []string{HealthOK, HealthLocked, HealthTimeout, HealthError, HealthUnauthorized}

// featureMetrics are the metrics of the features behind the tools: the wall,
// the add-on and stats caches, batches, logs, the sign-in, and the accounts.
type featureMetrics struct {
	wallRefusals *prometheus.CounterVec
	addonLookups *prometheus.CounterVec
	statsTokens  *prometheus.CounterVec
	promQL       *prometheus.CounterVec
	discovery    *prometheus.CounterVec

	cellarRequests  *prometheus.CounterVec
	cellarPresigned *prometheus.CounterVec

	toolsInFlight prometheus.Gauge
	batchItems    *prometheus.CounterVec

	logReadsInFlight prometheus.Gauge
	logReadsRefused  prometheus.Counter
	logLinesSkipped  prometheus.Counter
	scrubEntries     prometheus.Gauge
	retiredValues    prometheus.Gauge

	healthChecks *prometheus.CounterVec

	signIns       *prometheus.CounterVec
	selections    *prometheus.CounterVec
	grantsSaved   *prometheus.CounterVec
	grantSwitches *prometheus.CounterVec

	users       prometheus.Gauge
	connections prometheus.Gauge
	clients     *prometheus.GaugeVec
	activeUsers *prometheus.GaugeVec
	jobRuns     *prometheus.CounterVec
	purged      *prometheus.CounterVec
}

var (
	_ clever.Observer = (*Metrics)(nil)
	_ cellar.Observer = (*Metrics)(nil)
)

// newFeatureMetrics creates the feature metrics and registers them on reg.
func newFeatureMetrics(reg prometheus.Registerer) featureMetrics {
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: namespace, Name: name, Help: help}, labels)
	}
	gauge := func(name, help string) prometheus.Gauge {
		return prometheus.NewGauge(prometheus.GaugeOpts{Namespace: namespace, Name: name, Help: help})
	}

	f := featureMetrics{
		wallRefusals: counter("wall_refusals_total", "Clever Cloud calls the grant wall refused, by the part of the selection that refused.", labelReason),
		addonLookups: counter("addon_lookups_total", "Add-on id resolutions of the wall, by result (cache_hit, resolved, failed).", labelResult),
		statsTokens:  counter("stats_token_requests_total", "Metrics read-token requests, by result (cache_hit, minted, failed).", labelResult),
		promQL:       counter("promql_queries_total", "Free-form PromQL query calls, by mode (instant, range) and result (ok, refused, failed).", labelMode, labelResult),
		discovery:    counter("metric_discovery_total", "Metric name listings, by scope (organisation, resource) and result (ok, refused, failed).", labelScope, labelResult),

		cellarRequests:  counter("cellar_requests_total", "Requests sent to Cellar (S3), by operation and result (ok, not_found, denied, rate_limited, failed).", labelOperation, labelResult),
		cellarPresigned: counter("cellar_presigned_links_total", "Presigned Cellar links signed (no request is sent for them), by method (GET, PUT).", labelMethod),

		healthChecks: counter("health_checks_total", "Requests to the health endpoint, by result (ok, locked, timeout, error, unauthorized).", labelResult),

		toolsInFlight: gauge("tool_calls_in_flight", "Tool calls running now."),
		batchItems:    counter("batch_items_total", "Items of batch calls by tool and result (ok, failed, remaining).", labelTool, labelResult),

		logReadsInFlight: gauge("log_reads_in_flight", "Log reads holding a slot of the process-wide log gate now."),
		logReadsRefused: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "log_reads_refused_total",
			Help: "Log reads refused because no slot of the log gate freed in time.",
		}),
		logLinesSkipped: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "log_lines_skipped_total",
			Help: "Log events skipped whole because they exceeded the per-event size cap.",
		}),
		scrubEntries:  gauge("scrub_cache_entries", "Scrubbers held in the log scrub cache."),
		retiredValues: gauge("retired_secret_values", "Old values of changed secrets held to scrub logs."),

		signIns:       counter("sign_ins_total", "Clever Cloud sign-ins by outcome (ok, denied, not_completed, clever_failed, missing_rights, failed).", labelResult),
		selections:    counter("selections_total", "Selection page submissions by outcome (saved, rerendered, refused, invalid, failed).", labelResult),
		grantsSaved:   counter("grants_saved_total", "Connections saved, by access level and organisation and resource modes.", labelAccess, labelOrgs, labelResources),
		grantSwitches: counter("grant_switches_total", "Optional accesses turned on in saved connections (metrics, billing, delete, S3 list, S3 get, S3 write).", labelSwitch),

		users:       gauge("connected_users", "Users with a stored Clever Cloud token, read at each census."),
		connections: gauge("connections", "Connections (one per user and MCP client), read at each census."),
		clients: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Name: "mcp_clients",
			Help: "MCP clients known to the authorization server, by registration source (cimd, dcr), read at each census.",
		}, []string{labelSource}),
		activeUsers: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Name: "active_users",
			Help: "Users last seen within the window (1h, 24h), read at each census.",
		}, []string{labelWindow}),
		jobRuns: counter("job_runs_total", "Background job runs by job and result.", labelJob, labelResult),
		purged:  counter("purged_total", "Rows the daily purge deleted, by kind (users, clients, grants).", labelKind),
	}

	reg.MustRegister(f.wallRefusals, f.addonLookups, f.statsTokens, f.promQL, f.discovery, f.cellarRequests, f.cellarPresigned, f.toolsInFlight, f.batchItems,
		f.logReadsInFlight, f.logReadsRefused, f.logLinesSkipped, f.scrubEntries, f.retiredValues,
		f.healthChecks, f.signIns, f.selections, f.grantsSaved, f.grantSwitches,
		f.users, f.connections, f.clients, f.activeUsers, f.jobRuns, f.purged)

	return f
}

// HealthCheck records one request to the health endpoint, by result.
func (m *Metrics) HealthCheck(result string) {
	if m == nil {
		return
	}

	m.f.healthChecks.WithLabelValues(result).Inc()
}

// WallRefused implements clever.Observer.
func (m *Metrics) WallRefused(class string) {
	if m == nil {
		return
	}

	m.f.wallRefusals.WithLabelValues(class).Inc()
}

// AddonLookup implements clever.Observer.
func (m *Metrics) AddonLookup(result string) {
	if m == nil {
		return
	}

	m.f.addonLookups.WithLabelValues(result).Inc()
}

// StatsToken implements clever.Observer.
func (m *Metrics) StatsToken(result string) {
	if m == nil {
		return
	}

	m.f.statsTokens.WithLabelValues(result).Inc()
}

// PromQLQuery implements clever.Observer.
func (m *Metrics) PromQLQuery(mode, result string) {
	if m == nil {
		return
	}

	m.f.promQL.WithLabelValues(mode, result).Inc()
}

// MetricsDiscovery implements clever.Observer.
func (m *Metrics) MetricsDiscovery(scope, result string) {
	if m == nil {
		return
	}

	m.f.discovery.WithLabelValues(scope, result).Inc()
}

// Request implements cellar.Observer.
func (m *Metrics) Request(operation, result string) {
	if m == nil {
		return
	}

	m.f.cellarRequests.WithLabelValues(operation, result).Inc()
}

// Presigned implements cellar.Observer.
func (m *Metrics) Presigned(method string) {
	if m == nil {
		return
	}

	m.f.cellarPresigned.WithLabelValues(method).Inc()
}

// ToolStart counts one more tool call running.
func (m *Metrics) ToolStart() {
	if m == nil {
		return
	}

	m.f.toolsInFlight.Inc()
}

// ToolEnd counts one tool call less running.
func (m *Metrics) ToolEnd() {
	if m == nil {
		return
	}

	m.f.toolsInFlight.Dec()
}

// BatchItems records the items of one finished write call.
func (m *Metrics) BatchItems(tool string, ok, failed, remaining int) {
	if m == nil {
		return
	}

	m.f.batchItems.WithLabelValues(tool, BatchItemOK).Add(float64(ok))
	m.f.batchItems.WithLabelValues(tool, BatchItemFailed).Add(float64(failed))
	m.f.batchItems.WithLabelValues(tool, BatchItemRemaining).Add(float64(remaining))
}

// LogReadStart counts one more log read holding a gate slot.
func (m *Metrics) LogReadStart() {
	if m == nil {
		return
	}

	m.f.logReadsInFlight.Inc()
}

// LogReadEnd counts one log read less holding a gate slot.
func (m *Metrics) LogReadEnd() {
	if m == nil {
		return
	}

	m.f.logReadsInFlight.Dec()
}

// LogReadRefused records a log read the gate refused.
func (m *Metrics) LogReadRefused() {
	if m == nil {
		return
	}

	m.f.logReadsRefused.Inc()
}

// LogLinesSkipped records n log events skipped whole for their size.
func (m *Metrics) LogLinesSkipped(n int) {
	if m == nil || n <= 0 {
		return
	}

	m.f.logLinesSkipped.Add(float64(n))
}

// SetMemoryStores records the sizes of the in-memory scrub cache and of the
// store of retired secret values.
func (m *Metrics) SetMemoryStores(scrubEntries, retiredValues int) {
	if m == nil {
		return
	}

	m.f.scrubEntries.Set(float64(scrubEntries))
	m.f.retiredValues.Set(float64(retiredValues))
}

// SignIn records the outcome of one Clever Cloud sign-in.
func (m *Metrics) SignIn(result string) {
	if m == nil {
		return
	}

	m.f.signIns.WithLabelValues(result).Inc()
}

// Selection records the outcome of one selection page submission.
func (m *Metrics) Selection(result string) {
	if m == nil {
		return
	}

	m.f.selections.WithLabelValues(result).Inc()
}

// GrantSaved records one saved connection: its access and modes, and each
// optional switch turned on.
func (m *Metrics) GrantSaved(access, orgs, resources string, switches ...string) {
	if m == nil {
		return
	}

	m.f.grantsSaved.WithLabelValues(access, orgs, resources).Inc()

	for _, name := range switches {
		m.f.grantSwitches.WithLabelValues(name).Inc()
	}
}

// Census records the counts read from the database. Aggregates only: no label
// carries a user or client identifier.
func (m *Metrics) Census(c store.Census) {
	if m == nil {
		return
	}

	m.f.users.Set(float64(c.Users))
	m.f.connections.Set(float64(c.Connections))
	m.f.clients.WithLabelValues(ClientCIMD).Set(float64(c.ClientsCIMD))
	m.f.clients.WithLabelValues(ClientDCR).Set(float64(c.ClientsDCR))
	m.f.activeUsers.WithLabelValues(ActiveHour).Set(float64(c.ActiveHour))
	m.f.activeUsers.WithLabelValues(ActiveDay).Set(float64(c.ActiveDay))
}

// JobRun records one run of a background job.
func (m *Metrics) JobRun(job string, err error) {
	if m == nil {
		return
	}

	result := JobOK
	if err != nil {
		result = JobError
	}

	m.f.jobRuns.WithLabelValues(job, result).Inc()
}

// Purged records n rows of kind the purge deleted.
func (m *Metrics) Purged(kind string, n int) {
	if m == nil || n <= 0 {
		return
	}

	m.f.purged.WithLabelValues(kind).Add(float64(n))
}
