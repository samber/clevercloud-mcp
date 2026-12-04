package clever

import (
	"context"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Constants the external tests need to drive the add-on cache and the log cap.
const (
	AddonCacheTTL = addonCacheTTL
	MaxLogLines   = maxLogEvents
)

// StatsToken exposes the token step on its own, so a test can reach it
// without checkMetricsTarget in front.
func (u *UserClient) StatsToken(ctx context.Context, org string, kind grants.Kind, id string) (string, error) {
	return u.statsToken(ctx, org, kind, id)
}

// StatsTokenCacheTTL is how long a minted token is reused.
const StatsTokenCacheTTL = statsTokenCacheTTL
