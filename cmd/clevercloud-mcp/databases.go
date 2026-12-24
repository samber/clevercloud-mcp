package main

import (
	"time"

	"github.com/samber/clevercloud-mcp/internal/config"
	"github.com/samber/clevercloud-mcp/internal/dbquery"
	"github.com/samber/clevercloud-mcp/internal/tools"
)

// databaseConfig turns the flags of the database tools into their configuration.
// The runner stays nil: the tools use the real one.
func databaseConfig(cfg config.Config) tools.DatabaseConfig {
	lim := dbquery.DefaultLimits()
	lim.Timeout = time.Duration(cfg.DBQueryTimeoutSeconds) * time.Second
	lim.MaxRows = cfg.DBMaxRows
	lim.MaxBytes = cfg.DBMaxResultBytes
	lim.RequireTLS = cfg.DBRequireTLS

	return tools.DatabaseConfig{Limits: lim, MaxConnections: cfg.DBMaxConnections, AcceptSelfSigned: cfg.DBAcceptSelfSigned}
}
