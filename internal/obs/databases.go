package obs

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// labelEngine is the label of the database engine.
const labelEngine = "engine"

// Values of the engine label: the three database tools.
const (
	DBEnginePostgreSQL = "postgresql"
	DBEngineMySQL      = "mysql"
	DBEngineRedis      = "redis"
)

// DBEngines lists the values of the engine label.
var DBEngines = []string{DBEnginePostgreSQL, DBEngineMySQL, DBEngineRedis}

// Values of the mode label of db_queries_total.
const (
	DBModeRead  = "read"
	DBModeWrite = "write"
)

// DBModes lists the values of the mode label.
var DBModes = []string{DBModeRead, DBModeWrite}

// Values of the result label of db_queries_total: the call ran (ok), the database
// answered an error (engine_error), refused the login (auth), could not be reached
// (unreachable), or the call ran out of time (timeout); the server refused the
// statement before connecting (invalid), or failed itself (failed).
const (
	DBResultOK          = "ok"
	DBResultEngineError = "engine_error"
	DBResultAuth        = "auth"
	DBResultUnreachable = "unreachable"
	DBResultTimeout     = "timeout"
	DBResultInvalid     = "invalid"
	DBResultFailed      = "failed"
)

// DBResults lists the values of the result label of db_queries_total.
var DBResults = []string{DBResultOK, DBResultEngineError, DBResultAuth, DBResultUnreachable, DBResultTimeout, DBResultInvalid, DBResultFailed}

// Values of the reason label of db_refused_total: a call refused before it opened
// a connection. The grant's own refusals are counted by wall_refusals_total.
const (
	// DBRefusedBusy is a call that found no connection slot in time.
	DBRefusedBusy = "busy"
	// DBRefusedNoReadOnlyUser is a PostgreSQL or MySQL read the provider gave no
	// read-only user for: read mode never falls back to the owner.
	DBRefusedNoReadOnlyUser = "no_read_only_user"
	// DBRefusedWrongProvider is an add-on of another kind than the tool's engine.
	DBRefusedWrongProvider = "wrong_provider"
	// DBRefusedSettings is an add-on whose environment lacks its connection settings.
	DBRefusedSettings = "incomplete_settings"
)

// DBRefusals lists the values of the reason label of db_refused_total.
var DBRefusals = []string{DBRefusedBusy, DBRefusedNoReadOnlyUser, DBRefusedWrongProvider, DBRefusedSettings}

// Switches of grant_switches_total for the database blocks: one per engine and
// level. A write switch also counts its read switch.
const (
	SwitchPostgresRead  = "postgresql_read"
	SwitchPostgresWrite = "postgresql_write"
	SwitchMySQLRead     = "mysql_read"
	SwitchMySQLWrite    = "mysql_write"
	SwitchRedisRead     = "redis_read"
	SwitchRedisWrite    = "redis_write"
	// SwitchRedisPlaintext is the opt-in to plain text for a Redis add-on without TLS.
	SwitchRedisPlaintext = "redis_plaintext"
	// SwitchAcceptSelfSigned is the opt-in to an unverified certificate on PostgreSQL and MySQL.
	SwitchAcceptSelfSigned = "accept_self_signed"
)

// DatabaseSwitches lists the database values of the switch label.
var DatabaseSwitches = []string{
	SwitchPostgresRead, SwitchPostgresWrite, SwitchMySQLRead, SwitchMySQLWrite, SwitchRedisRead, SwitchRedisWrite,
	SwitchRedisPlaintext, SwitchAcceptSelfSigned,
}

// Values of the relaxation label of db_tls_relaxed_total.
const (
	// DBRelaxPlaintext is a Redis call that ran without TLS.
	DBRelaxPlaintext = "plaintext"
	// DBRelaxSelfSigned is a PostgreSQL or MySQL call that ran with an unverified certificate.
	DBRelaxSelfSigned = "self_signed"
)

// DBRelaxations lists the values of the relaxation label.
var DBRelaxations = []string{DBRelaxPlaintext, DBRelaxSelfSigned}

// labelRelaxation is the label of the TLS rule a call relaxed.
const labelRelaxation = "relaxation"

// dbDurationBuckets cover a connect plus one statement: a few ms to the 15 s default timeout.
var dbDurationBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20}

// databaseMetrics are the metrics of the database tools.
type databaseMetrics struct {
	queries     *prometheus.CounterVec
	duration    *prometheus.HistogramVec
	refused     *prometheus.CounterVec
	connections prometheus.Gauge
	relaxed     *prometheus.CounterVec
}

func newDatabaseMetrics(reg prometheus.Registerer) databaseMetrics {
	d := databaseMetrics{
		queries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "db_queries_total",
			Help: "Database tool calls that reached a database, by engine, mode (read, write) and result.",
		}, []string{labelEngine, labelMode, labelResult}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "db_query_duration_seconds",
			Help:    "Seconds from opening the connection to closing it, by engine.",
			Buckets: dbDurationBuckets,
		}, []string{labelEngine}),
		refused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "db_refused_total",
			Help: "Database tool calls refused before a connection was opened, by engine and reason.",
		}, []string{labelEngine, labelReason}),
		connections: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Name: "db_connections_in_flight",
			Help: "Database connections open now, across every user.",
		}),
		relaxed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "db_tls_relaxed_total",
			Help: "Database tool calls that ran with a relaxed TLS rule the connection opted into, by engine and relaxation.",
		}, []string{labelEngine, labelRelaxation}),
	}

	reg.MustRegister(d.queries, d.duration, d.refused, d.connections, d.relaxed)

	return d
}

// DBQuery records one call that reached a database.
func (m *Metrics) DBQuery(engine, mode, result string, took time.Duration) {
	if m == nil {
		return
	}

	m.d.queries.WithLabelValues(engine, mode, result).Inc()
	m.d.duration.WithLabelValues(engine).Observe(took.Seconds())
}

// DBRefused records a database call refused before it opened a connection.
func (m *Metrics) DBRefused(engine, reason string) {
	if m == nil {
		return
	}

	m.d.refused.WithLabelValues(engine, reason).Inc()
}

// DBConnectionStart records a connection slot taken.
func (m *Metrics) DBConnectionStart() {
	if m == nil {
		return
	}

	m.d.connections.Inc()
}

// DBConnectionEnd records a connection slot freed.
func (m *Metrics) DBConnectionEnd() {
	if m == nil {
		return
	}

	m.d.connections.Dec()
}

// DBTLSRelaxed records a database call that ran with a relaxed TLS rule.
func (m *Metrics) DBTLSRelaxed(engine, relaxation string) {
	if m == nil {
		return
	}

	m.d.relaxed.WithLabelValues(engine, relaxation).Inc()
}
