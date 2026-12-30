package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	// otherCleverUser is a second user the fake knows.
	otherCleverUser = "user_2"
	// clientForAdapter is the connection the adapter tests bind clients to.
	clientForAdapter = "client-adapter"
)

// clientsFixture is the adapter on a store holding two signed-in users.
type clientsFixture struct {
	clients     cleverClients
	st          *store.Store
	user, other store.User
	fake        *clevertest.Server
}

func newClientsFixture(t *testing.T) *clientsFixture {
	t.Helper()

	ctx := context.Background()
	fake := clevertest.New(t)
	cred := fake.AddUser(testCleverUser, accountOrgs())
	otherCred := fake.AddUser(otherCleverUser, []clevertest.Org{{ID: otherCleverUser, Name: "bob"}})
	st := openTestStore(t)

	f := &clientsFixture{st: st, fake: fake}

	for id, c := range map[string]clever.Credentials{testCleverUser: cred, otherCleverUser: otherCred} {
		u, err := st.UpsertUser(ctx, id, "")
		if err != nil {
			t.Fatalf("UpsertUser: %v", err)
		}

		if err := st.SaveCleverToken(ctx, u.ID, store.CleverToken{Token: c.Token, Secret: c.Secret}); err != nil {
			t.Fatalf("SaveCleverToken: %v", err)
		}

		if id == testCleverUser {
			f.user = u
		} else {
			f.other = u
		}
	}

	f.clients = cleverClients{
		st:     st,
		client: clever.New(clever.Config{BaseURL: fake.URL(), Consumer: fake.Consumer(), HTTP: http.DefaultClient}),
	}

	return f
}

// grantOf is a read-only grant of userID on the Acme organisation's api-prod application.
func grantOf(userID string) grants.Grant {
	return grants.Grant{
		UserID: userID, ClientID: clientForAdapter, Access: grants.AccessRead,
		OrgMode: grants.ModeOnly, Orgs: []string{orgAcme},
		ResourceMode: grants.ModeOnly, Apps: []string{appAPI},
	}
}

func TestCleverClients_ActsAsTheUserInsideTheirGrant(t *testing.T) {
	t.Parallel()

	f := newClientsFixture(t)

	uc, err := f.clients.Client(t.Context(), f.user.ID, grantOf(f.user.ID))
	if err != nil {
		t.Fatalf("Client: %v", err)
	}

	apps, err := uc.Applications(t.Context(), orgAcme)
	if err != nil {
		t.Fatalf("Applications: %v", err)
	}

	if len(apps) != 1 || apps[0].ID != appAPI {
		t.Errorf("applications = %+v, want only the granted %s", apps, appAPI)
	}

	if _, err := uc.Application(t.Context(), orgAcme, appWeb); !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Errorf("a non-granted application: err = %v, want ErrResourceNotGranted", err)
	}

	for _, r := range f.fake.Requests() {
		if r.User != testCleverUser {
			t.Errorf("request %s %s ran as %q, want the stored user", r.Method, r.Path, r.User)
		}
	}
}

// TestCleverClients_RefusesAnotherUsersGrant: the grant of one connection
// must never drive another user's token. A call made with user B's id and user
// A's grant (a wiring slip, or a bug upstream of the adapter) fails closed.
func TestCleverClients_RefusesAnotherUsersGrant(t *testing.T) {
	t.Parallel()

	f := newClientsFixture(t)

	for name, g := range map[string]grants.Grant{
		"grant of another user": grantOf(f.user.ID),
		"grant without a user":  grantOf(""),
	} {
		uc, err := f.clients.Client(t.Context(), f.other.ID, g)
		if !errors.Is(err, clever.ErrNoGrant) || uc != nil {
			t.Errorf("%s: client = %v, err = %v; want clever.ErrNoGrant", name, uc, err)
		}
	}

	if got := f.fake.Requests(); len(got) != 0 {
		t.Errorf("%d request(s) reached Clever Cloud, want none", len(got))
	}

	if _, err := f.clients.Client(t.Context(), "", grantOf("")); !errors.Is(err, clever.ErrNoGrant) {
		t.Errorf("empty user id: err = %v, want clever.ErrNoGrant", err)
	}
}

func TestCleverClients_UserWithoutTokenIsUpstreamAuth(t *testing.T) {
	t.Parallel()

	f := newClientsFixture(t)

	if err := f.st.DeleteUser(t.Context(), f.user.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}

	_, err := f.clients.Client(t.Context(), f.user.ID, grantOf(f.user.ID))
	if !errors.Is(err, clever.ErrUpstreamAuth) {
		t.Errorf("err = %v, want clever.ErrUpstreamAuth for a deleted user", err)
	}

	// A user with a row but no token (a sign-in cut before it saved one).
	u, err := f.st.UpsertUser(t.Context(), "user_no_token", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if _, err := f.clients.Client(t.Context(), u.ID, grantOf(u.ID)); !errors.Is(err, clever.ErrUpstreamAuth) {
		t.Errorf("user without a token: err = %v, want clever.ErrUpstreamAuth", err)
	}
}

// TestCleverClients_ReadsTheTokenOnEveryCall: nothing is cached between calls, so
// the token a sign-in replaced is the one the next call uses.
func TestCleverClients_ReadsTheTokenOnEveryCall(t *testing.T) {
	t.Parallel()

	f := newClientsFixture(t)

	if _, err := f.clients.Client(t.Context(), f.user.ID, grantOf(f.user.ID)); err != nil {
		t.Fatalf("first Client: %v", err)
	}

	// The user's sign-in replaces the stored token by one the fake does not know.
	if err := f.st.SaveCleverToken(t.Context(), f.user.ID, store.CleverToken{Token: "replaced", Secret: "replaced"}); err != nil {
		t.Fatalf("SaveCleverToken: %v", err)
	}

	uc, err := f.clients.Client(t.Context(), f.user.ID, grantOf(f.user.ID))
	if err != nil {
		t.Fatalf("second Client: %v", err)
	}

	if _, err := uc.Applications(t.Context(), orgAcme); !errors.Is(err, clever.ErrUpstreamAuth) {
		t.Errorf("err = %v, want clever.ErrUpstreamAuth: the new call used a cached token", err)
	}
}
