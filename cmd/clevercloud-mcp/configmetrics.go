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
		{Name: "dcr_enabled", Help: "1 when OAuth Dynamic Client Registration is on (--enable-dcr), else 0.", Value: obs.Flag(cfg.EnableDCR)},
	}
}
