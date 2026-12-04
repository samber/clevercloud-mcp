package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/store"
)

// cleverClients hands the tools a Clever Cloud client acting as one user and
// bound to one connection's grant. It implements tools.CleverClients.
//
// It keeps nothing between calls: each call reads the user's token from the
// store and decrypts it, so a token the user replaced or the purge deleted is
// never used again, and no secret outlives the request that needs it.
type cleverClients struct {
	st     *store.Store
	client *clever.Client
}

// Client returns the user's client bound to g. g must be the grant of that user:
// a grant of another user would have the client act with this user's token
// inside someone else's selection, so it is refused (fail closed, as the
// wall's own checks are). A user with no stored token, such as one purged or
// disconnected since the access token was issued, gets clever.ErrUpstreamAuth,
// which the tools turn into "reconnect this connector". A 401 from Clever
// Cloud on a later call surfaces the same way; the stored token is left for
// the user's next sign-in to replace, because a 401 is no proof that the
// token is gone for good.
func (c cleverClients) Client(ctx context.Context, userID string, g grants.Grant) (*clever.UserClient, error) {
	if userID == "" || g.UserID != userID {
		return nil, fmt.Errorf("%w: the grant belongs to another user", clever.ErrNoGrant)
	}

	tok, err := c.st.CleverToken(ctx, userID)

	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, clever.ErrUpstreamAuth
	case err != nil:
		return nil, fmt.Errorf("load the Clever Cloud token: %w", err)
	}

	return c.client.For(clever.Credentials{Token: tok.Token, Secret: tok.Secret}, g), nil
}
