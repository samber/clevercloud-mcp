package store

import (
	"context"
	"fmt"
	"time"

	"github.com/samber/clevercloud-mcp/internal/mcpauth"
)

const (
	// activeHourWindow and activeDayWindow are the two recencies Census counts
	// active users over: the last hour shows who is working now, the last day
	// the daily audience.
	activeHourWindow = time.Hour
	activeDayWindow  = 24 * time.Hour
)

// Census counts what the database holds, for metrics. Aggregates only: it
// never returns a row, an id or a name.
type Census struct {
	// Users have a stored Clever Cloud token.
	Users int
	// ClientsCIMD and ClientsDCR are the MCP clients the authorization server
	// knows, by how they were registered.
	ClientsCIMD, ClientsDCR int
	// Connections are grants: one per user and MCP client.
	Connections int
	// ActiveHour and ActiveDay count the users last seen within the window. The
	// last_seen_at flush runs every minute, so a count lags by up to that.
	ActiveHour, ActiveDay int
}

// Census reads the counts in one statement, so they are consistent with each
// other. now is the end of the windows.
func (s *Store) Census(ctx context.Context, now time.Time) (Census, error) {
	var c Census

	err := s.db.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM users),
		        (SELECT COUNT(*) FROM auth_clients WHERE source = ?),
		        (SELECT COUNT(*) FROM auth_clients WHERE source = ?),
		        (SELECT COUNT(*) FROM grants),
		        (SELECT COUNT(*) FROM users WHERE last_seen_at >= ?),
		        (SELECT COUNT(*) FROM users WHERE last_seen_at >= ?)`,
		mcpauth.ClientSourceCIMD, mcpauth.ClientSourceDCR,
		now.Add(-activeHourWindow).Unix(), now.Add(-activeDayWindow).Unix(),
	).Scan(&c.Users, &c.ClientsCIMD, &c.ClientsDCR, &c.Connections, &c.ActiveHour, &c.ActiveDay)
	if err != nil {
		return Census{}, fmt.Errorf("store: census: %w", err)
	}

	return c, nil
}
