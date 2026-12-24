package main

import (
	"github.com/samber/clevercloud-mcp/internal/config"
	"github.com/samber/clevercloud-mcp/internal/obs"
)

// configSettings lists the configured limits and switches the instance exposes
// as config_* gauges, so a dashboard can read them beside the live values.
// Only numbers and switches: never a secret, a URL or an identifier. The
// in-flight cap has its own gauge, requests_in_flight_max.
func configSettings(cfg config.Config) []obs.Setting {
	return []obs.Setting{
		{Name: "rate_limit_reads_per_minute", Help: "Reads per minute allowed to each user (--rate-limit-reads).", Value: float64(cfg.RateLimitReads)},
		{Name: "rate_limit_writes_per_minute", Help: "Writes per minute allowed to each user (--rate-limit-writes).", Value: float64(cfg.RateLimitWrites)},
		{Name: "rate_limit_global_per_minute", Help: "Requests per minute allowed across all users (--rate-limit-global).", Value: float64(cfg.RateLimitGlobal)},
		{Name: "max_in_flight_streams", Help: "Listen streams allowed open at once across all users (--max-in-flight-streams).", Value: float64(cfg.MaxInFlightStreams)},
		{Name: "max_stream_lifetime_seconds", Help: "Seconds after which a listen stream is ended (--max-stream-lifetime).", Value: cfg.MaxStreamLifetime.Seconds()},
		{Name: "db_query_timeout_seconds", Help: "Seconds one database tool call may take (--db-query-timeout-seconds).", Value: float64(cfg.DBQueryTimeoutSeconds)},
		{Name: "db_max_rows", Help: "Most rows a database tool call may return (--db-max-rows).", Value: float64(cfg.DBMaxRows)},
		{Name: "db_max_result_bytes", Help: "Bytes of rows one database answer may hold (--db-max-result-bytes).", Value: float64(cfg.DBMaxResultBytes)},
		{Name: "db_max_connections", Help: "Database connections open at once in the process (--db-max-connections).", Value: float64(cfg.DBMaxConnections)},
		{Name: "db_accept_self_signed", Help: "1 when PostgreSQL and MySQL add-ons on Clever Cloud hosts are reached without certificate verification (--db-accept-self-signed), else 0.", Value: obs.Flag(cfg.DBAcceptSelfSigned)},
		{Name: "db_require_tls", Help: "1 when database connections must use verified TLS (--db-require-tls), else 0.", Value: obs.Flag(cfg.DBRequireTLS)},
		{Name: "dcr_enabled", Help: "1 when OAuth Dynamic Client Registration is on (--enable-dcr), else 0.", Value: obs.Flag(cfg.EnableDCR)},
	}
}
