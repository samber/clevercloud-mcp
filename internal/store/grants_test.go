package store

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// appOne is a sample app id reused across tests.
const (
	appOne = "app_1"
	appTwo = "app_2"
)

func newGrantUser(t *testing.T, s *Store, cleverID string) string {
	t.Helper()

	u, err := s.UpsertUser(context.Background(), cleverID)
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	return u.ID
}

func sampleGrant(userID, clientID string) grants.Grant {
	return grants.Grant{
		UserID: userID, ClientID: clientID,
		Access: grants.AccessWrite, OrgMode: grants.ModeOnly, ResourceMode: grants.ModeOnly,
		MetricsEnabled: true, BillingEnabled: true, DeleteEnabled: true,
		S3ListEnabled: true, S3GetEnabled: true, S3WriteEnabled: true,
		Orgs:   []string{"orga_z", "orga_a"},
		Apps:   []string{appTwo, appOne},
		Addons: []string{"addon_9"},
	}
}

// A grant saved without the billing and delete switches reads back with both off,
// and a replace turns them off again.
func TestSaveGrant_BillingAndDeleteSwitchesDefaultOffAndReplace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u-switches")

	if err := s.SaveGrant(ctx, sampleGrant(uid, "c1")); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	off := sampleGrant(uid, "c1")
	off.BillingEnabled, off.DeleteEnabled = false, false

	if err := s.SaveGrant(ctx, off); err != nil {
		t.Fatalf("SaveGrant replace: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if got.BillingEnabled || got.DeleteEnabled {
		t.Fatalf("switches survived a replace: billing=%v delete=%v", got.BillingEnabled, got.DeleteEnabled)
	}
}

// Each S3 switch is stored on its own: turning one off on a replace leaves the others as saved.
func TestSaveGrant_S3SwitchesAreIndependentAndReplace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u-s3")

	all := sampleGrant(uid, "c1")
	if err := s.SaveGrant(ctx, all); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if !got.S3ListEnabled || !got.S3GetEnabled || !got.S3WriteEnabled {
		t.Fatalf("S3 switches did not round-trip: %+v", got)
	}

	for _, tc := range []struct {
		name             string
		list, get, write bool
	}{
		{"list only", true, false, false},
		{"get only", false, true, false},
		{"write only", false, false, true},
		{"none", false, false, false},
	} {
		g := sampleGrant(uid, "c1")
		g.S3ListEnabled, g.S3GetEnabled, g.S3WriteEnabled = tc.list, tc.get, tc.write

		if err := s.SaveGrant(ctx, g); err != nil {
			t.Fatalf("%s: SaveGrant: %v", tc.name, err)
		}

		got, err := s.GrantFor(ctx, uid, "c1")
		if err != nil {
			t.Fatalf("%s: GrantFor: %v", tc.name, err)
		}

		if got.S3ListEnabled != tc.list || got.S3GetEnabled != tc.get || got.S3WriteEnabled != tc.write {
			t.Fatalf("%s: got list=%v get=%v write=%v", tc.name, got.S3ListEnabled, got.S3GetEnabled, got.S3WriteEnabled)
		}
	}
}

func grantRowCounts(t *testing.T, s *Store) (g, items int) {
	t.Helper()

	ctx := context.Background()
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM grants`).Scan(&g); err != nil {
		t.Fatalf("count grants: %v", err)
	}

	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM grant_items`).Scan(&items); err != nil {
		t.Fatalf("count grant_items: %v", err)
	}

	return g, items
}

func TestSaveGrant_RoundTrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")
	want := sampleGrant(uid, "c1")

	if err := s.SaveGrant(ctx, want); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestSaveGrant_EmptyListsStayEmpty(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")
	g := grants.Grant{UserID: uid, ClientID: "c1", Access: grants.AccessRead, OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll}

	if err := s.SaveGrant(ctx, g); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if len(got.Orgs) != 0 || len(got.Apps) != 0 || len(got.Addons) != 0 || got.MetricsEnabled {
		t.Errorf("got %+v, want empty lists and metrics off", got)
	}

	// Lists are consistently nil when empty.
	if got.Orgs != nil || got.Apps != nil || got.Addons != nil {
		t.Errorf("empty lists must read back nil, got %+v", got)
	}
}

func TestSaveGrant_DuplicateIDsCollapse(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")
	g := sampleGrant(uid, "c1")
	g.Apps = []string{"app_1", appTwo, appOne}

	if err := s.SaveGrant(ctx, g); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if want := []string{appOne, appTwo}; !reflect.DeepEqual(got.Apps, want) {
		t.Errorf("Apps = %v, want %v", got.Apps, want)
	}
}

func TestGrantFor_PreservesListOrder(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")
	g := sampleGrant(uid, "c1")
	g.Orgs = []string{"orga_9", "orga_1", "orga_5", "orga_3"}

	if err := s.SaveGrant(ctx, g); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if !reflect.DeepEqual(got.Orgs, g.Orgs) {
		t.Errorf("Orgs = %v, want %v", got.Orgs, g.Orgs)
	}
}

func TestSaveGrant_ReplacesPreviousForSameClient(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")

	if err := s.SaveGrant(ctx, sampleGrant(uid, "c1")); err != nil {
		t.Fatalf("first SaveGrant: %v", err)
	}

	next := grants.Grant{
		UserID: uid, ClientID: "c1", Access: grants.AccessRead, OrgMode: grants.ModeOnly, ResourceMode: grants.ModeAll,
		Orgs: []string{"orga_new"},
	}
	if err := s.SaveGrant(ctx, next); err != nil {
		t.Fatalf("second SaveGrant: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if !reflect.DeepEqual(got, next) {
		t.Errorf("got %+v, want %+v", got, next)
	}

	if g, items := grantRowCounts(t, s); g != 1 || items != 1 {
		t.Errorf("rows = %d grants, %d items; want 1, 1 (old items gone)", g, items)
	}
}

func TestSaveGrant_TwoClientsKeepTwoGrants(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")
	a, b := sampleGrant(uid, "c1"), sampleGrant(uid, "c2")
	b.Apps = []string{"only_b"}

	for _, g := range []grants.Grant{a, b} {
		if err := s.SaveGrant(ctx, g); err != nil {
			t.Fatalf("SaveGrant %s: %v", g.ClientID, err)
		}
	}

	gotA, err := s.GrantFor(ctx, uid, "c1")
	if err != nil || !reflect.DeepEqual(gotA, a) {
		t.Errorf("c1 = %+v, %v; want %+v", gotA, err, a)
	}

	gotB, err := s.GrantFor(ctx, uid, "c2")
	if err != nil || !reflect.DeepEqual(gotB, b) {
		t.Errorf("c2 = %+v, %v; want %+v", gotB, err, b)
	}
}

// validationErrPrefix starts every error validGrant returns; a refusal by a
// database constraint or foreign key carries another prefix, so the test below
// proves the Go validation refused, not the schema behind it.
const validationErrPrefix = "store: grant:"

func TestSaveGrant_RejectsInvalidAndWritesNothing(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")

	// A valid grant for another pair must survive every refusal untouched.
	existing := sampleGrant(uid, "existing")
	if err := s.SaveGrant(ctx, existing); err != nil {
		t.Fatalf("SaveGrant existing: %v", err)
	}

	wantGrants, wantItems := grantRowCounts(t, s)

	tests := []struct {
		name   string
		mutate func(g *grants.Grant)
	}{
		{"empty user", func(g *grants.Grant) { g.UserID = "" }},
		{"empty client", func(g *grants.Grant) { g.ClientID = "" }},
		{"empty access", func(g *grants.Grant) { g.Access = "" }},
		{"unknown access", func(g *grants.Grant) { g.Access = "admin" }},
		{"empty org mode", func(g *grants.Grant) { g.OrgMode = "" }},
		{"unknown org mode", func(g *grants.Grant) { g.OrgMode = "some" }},
		{"empty res mode", func(g *grants.Grant) { g.ResourceMode = "" }},
		{"unknown res mode", func(g *grants.Grant) { g.ResourceMode = "none" }},
		{"mode access mixup", func(g *grants.Grant) { g.OrgMode = grants.Mode(grants.AccessRead) }},
	}

	// Sequential on purpose: parallel subtests would run after the checks below.
	for _, tc := range tests {
		g := sampleGrant(uid, "c1")
		tc.mutate(&g)

		err := s.SaveGrant(ctx, g)
		if err == nil {
			t.Errorf("%s: SaveGrant accepted an invalid grant", tc.name)
		} else if !strings.HasPrefix(err.Error(), validationErrPrefix) {
			t.Errorf("%s: err = %v, want a %q validation refusal", tc.name, err, validationErrPrefix)
		}

		if gotGrants, gotItems := grantRowCounts(t, s); gotGrants != wantGrants || gotItems != wantItems {
			t.Errorf("%s: rows = %d grants, %d items; want %d, %d", tc.name, gotGrants, gotItems, wantGrants, wantItems)
		}

		got, err := s.GrantFor(ctx, uid, "existing")
		if err != nil || !reflect.DeepEqual(got, existing) {
			t.Errorf("%s: existing grant = %+v, %v; want unchanged %+v", tc.name, got, err, existing)
		}
	}
}

func TestSaveGrant_UnknownUserRefused(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)

	if err := s.SaveGrant(ctx, sampleGrant("nobody", "c1")); err == nil {
		t.Fatal("SaveGrant accepted an unknown user")
	}

	if g, items := grantRowCounts(t, s); g != 0 || items != 0 {
		t.Errorf("rows = %d grants, %d items; want 0, 0 (no partial write)", g, items)
	}
}

func TestSaveGrant_FailedReplaceKeepsPrevious(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")
	prev := sampleGrant(uid, "c1")

	if err := s.SaveGrant(ctx, prev); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	// A canceled context fails the replace at its first statement.
	canceled, cancel := context.WithCancel(ctx)
	cancel()

	next := sampleGrant(uid, "c1")
	next.Apps = []string{"x"}

	if err := s.SaveGrant(canceled, next); err == nil {
		t.Fatal("SaveGrant succeeded on a canceled context")
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if !reflect.DeepEqual(got, prev) {
		t.Errorf("got %+v, want previous %+v", got, prev)
	}
}

func TestSaveGrant_FailedItemInsertKeepsPrevious(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")
	prev := sampleGrant(uid, "c1")

	if err := s.SaveGrant(ctx, prev); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	// The trigger makes the insert of one item fail after the old items were
	// deleted and the grant row updated, so only the transaction restores them.
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_item BEFORE INSERT ON grant_items
		WHEN NEW.item_id = 'boom' BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	bad := grants.Grant{
		UserID: uid, ClientID: "c1", Access: grants.AccessRead, OrgMode: grants.ModeAll, ResourceMode: grants.ModeOnly,
		Apps: []string{"ok", "boom"},
	}

	if err := s.SaveGrant(ctx, bad); err == nil {
		t.Fatal("SaveGrant succeeded despite a failing item insert")
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil || !reflect.DeepEqual(got, prev) {
		t.Errorf("got %+v, %v; want previous %+v", got, err, prev)
	}
}

func TestSaveGrant_EmptyItemIDRefused(t *testing.T) {
	t.Parallel()

	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")
	g := sampleGrant(uid, "c1")
	g.Addons = []string{"ok", ""}

	if err := s.SaveGrant(context.Background(), g); err == nil {
		t.Fatal("SaveGrant accepted an empty item id")
	}

	if n, items := grantRowCounts(t, s); n != 0 || items != 0 {
		t.Errorf("rows = %d, %d; want 0, 0", n, items)
	}
}

func TestGrantFor_UnknownIsErrNoGrant(t *testing.T) {
	t.Parallel()

	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")

	if _, err := s.GrantFor(context.Background(), uid, "missing"); !errors.Is(err, ErrNoGrant) {
		t.Errorf("err = %v, want ErrNoGrant", err)
	}
}

func TestDeleteGrant_ReturnsRemaining(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u1")

	for _, c := range []string{"c1", "c2"} {
		if err := s.SaveGrant(ctx, sampleGrant(uid, c)); err != nil {
			t.Fatalf("SaveGrant: %v", err)
		}
	}

	steps := []struct {
		client string
		want   int
	}{{"c1", 1}, {"c1", 1}, {"unknown", 1}, {"c2", 0}}
	for _, st := range steps {
		n, err := s.DeleteGrant(ctx, uid, st.client)
		if err != nil || n != st.want {
			t.Fatalf("DeleteGrant(%s) = %d, %v; want %d", st.client, n, err, st.want)
		}
	}

	if _, items := grantRowCounts(t, s); items != 0 {
		t.Errorf("%d items left after deleting every grant", items)
	}
}

func TestDeleteClientGrants_AllUsers(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	u1, u2 := newGrantUser(t, s, "u1"), newGrantUser(t, s, "u2")

	for _, g := range []grants.Grant{sampleGrant(u1, "c1"), sampleGrant(u2, "c1"), sampleGrant(u1, "c2")} {
		if err := s.SaveGrant(ctx, g); err != nil {
			t.Fatalf("SaveGrant: %v", err)
		}
	}

	if err := s.DeleteClientGrants(ctx, "c1"); err != nil {
		t.Fatalf("DeleteClientGrants: %v", err)
	}

	for _, u := range []string{u1, u2} {
		if _, err := s.GrantFor(ctx, u, "c1"); !errors.Is(err, ErrNoGrant) {
			t.Errorf("user %s c1: err = %v, want ErrNoGrant", u, err)
		}
	}

	if _, err := s.GrantFor(ctx, u1, "c2"); err != nil {
		t.Errorf("c2 grant lost: %v", err)
	}

	if g, items := grantRowCounts(t, s); g != 1 || items != 5 {
		t.Errorf("rows = %d grants, %d items; want 1, 5", g, items)
	}

	if err := s.DeleteClientGrants(ctx, "absent"); err != nil {
		t.Errorf("DeleteClientGrants(absent): %v", err)
	}
}

func TestDeleteUser_RemovesGrants(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	u1, u2 := newGrantUser(t, s, "u1"), newGrantUser(t, s, "u2")

	for _, g := range []grants.Grant{sampleGrant(u1, "c1"), sampleGrant(u1, "c2"), sampleGrant(u2, "c1")} {
		if err := s.SaveGrant(ctx, g); err != nil {
			t.Fatalf("SaveGrant: %v", err)
		}
	}

	if err := s.DeleteUser(ctx, u1); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}

	if g, items := grantRowCounts(t, s); g != 1 || items != 5 {
		t.Errorf("rows = %d grants, %d items; want only u2's: 1, 5", g, items)
	}

	if _, err := s.GrantFor(ctx, u2, "c1"); err != nil {
		t.Errorf("other user's grant lost: %v", err)
	}
}

func TestGrant_SurvivesRestart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db.sqlite")

	s, err := Open(ctx, path, mustKeyring(t, testKeyA))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	uid := newGrantUser(t, s, "u1")
	want := sampleGrant(uid, "c1")

	if err := s.SaveGrant(ctx, want); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2 := openAt(t, path, testKeyA)

	got, err := s2.GrantFor(ctx, uid, "c1")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("after restart got %+v, %v; want %+v", got, err, want)
	}
}

func TestAddGrantItem(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u-add")

	if err := s.SaveGrant(ctx, sampleGrant(uid, "c1")); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	if err := s.AddGrantItem(ctx, uid, "c1", grants.KindApp, "app_new"); err != nil {
		t.Fatalf("AddGrantItem: %v", err)
	}

	if err := s.AddGrantItem(ctx, uid, "c1", grants.KindAddon, "addon_new"); err != nil {
		t.Fatalf("AddGrantItem add-on: %v", err)
	}

	// Adding an id already listed changes nothing.
	if err := s.AddGrantItem(ctx, uid, "c1", grants.KindApp, appOne); err != nil {
		t.Fatalf("AddGrantItem duplicate: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if want := []string{appTwo, appOne, "app_new"}; !reflect.DeepEqual(got.Apps, want) {
		t.Fatalf("apps = %v, want %v", got.Apps, want)
	}

	if want := []string{"addon_9", "addon_new"}; !reflect.DeepEqual(got.Addons, want) {
		t.Fatalf("add-ons = %v, want %v", got.Addons, want)
	}

	// The rest of the grant is untouched.
	if got.Access != grants.AccessWrite || !got.MetricsEnabled || !got.BillingEnabled || !reflect.DeepEqual(got.Orgs, []string{"orga_z", "orga_a"}) {
		t.Fatalf("grant changed besides its items: %+v", got)
	}
}

func TestAddGrantItem_Refusals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u-add-refused")

	if err := s.AddGrantItem(ctx, uid, "no-such-client", grants.KindApp, "app_x"); !errors.Is(err, ErrNoGrant) {
		t.Fatalf("err = %v, want ErrNoGrant", err)
	}

	if err := s.SaveGrant(ctx, sampleGrant(uid, "c1")); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	for name, call := range map[string]func() error{
		"empty id":         func() error { return s.AddGrantItem(ctx, uid, "c1", grants.KindApp, "") },
		"organisation":     func() error { return s.AddGrantItem(ctx, uid, "c1", grants.KindOrg, "orga_x") },
		"unknown kind":     func() error { return s.AddGrantItem(ctx, uid, "c1", grants.Kind("zone"), "x") },
		"another user":     func() error { return s.AddGrantItem(ctx, "user_other", "c1", grants.KindApp, "app_x") },
		"another client":   func() error { return s.AddGrantItem(ctx, uid, "c2", grants.KindApp, "app_x") },
		"wrong user/empty": func() error { return s.AddGrantItem(ctx, "", "", grants.KindApp, "app_x") },
	} {
		if call() == nil {
			t.Errorf("%s: expected an error", name)
		}
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if want := []string{appTwo, appOne}; !reflect.DeepEqual(got.Apps, want) {
		t.Fatalf("a refused add changed the apps: %v", got.Apps)
	}
}

// The database switches round-trip, replace and default off; a write switch
// without its read switch is refused before any write.
func TestSaveGrant_DatabaseSwitches(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u-db-switches")

	g := sampleGrant(uid, "c1")
	g.SetDatabase(grants.EnginePostgreSQL, true, true)
	g.SetDatabase(grants.EngineRedis, true, false)

	if err := s.SaveGrant(ctx, g); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	want := map[grants.Engine][2]bool{
		grants.EnginePostgreSQL: {true, true},
		grants.EngineMySQL:      {false, false},
		grants.EngineRedis:      {true, false},
	}

	for engine, w := range want {
		if r, wr := got.DatabaseSwitches(engine); r != w[0] || wr != w[1] {
			t.Fatalf("%s switches = %v/%v, want %v/%v", engine, r, wr, w[0], w[1])
		}
	}

	// A replace without the switches turns them off.
	plain := sampleGrant(uid, "c1")
	if err := s.SaveGrant(ctx, plain); err != nil {
		t.Fatalf("SaveGrant replace: %v", err)
	}

	if got, err = s.GrantFor(ctx, uid, "c1"); err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	for _, e := range grants.Engines {
		if r, w := got.DatabaseSwitches(e); r || w {
			t.Fatalf("%s switches survived a replace", e)
		}
	}

	// Write without read never reaches the database.
	bad := sampleGrant(uid, "c2")
	bad.MySQLWrite = true

	if err := s.SaveGrant(ctx, bad); err == nil {
		t.Fatal("SaveGrant accepted a write switch without its read switch")
	}
}

func TestSaveGrant_TLSRelaxSwitches(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u-tls-relax")

	g := sampleGrant(uid, "c1")
	g.SetDatabase(grants.EnginePostgreSQL, true, false)
	g.SetDatabase(grants.EngineRedis, true, false)
	g.AcceptSelfSigned, g.RedisPlaintext = true, true

	if err := s.SaveGrant(ctx, g); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	got, err := s.GrantFor(ctx, uid, "c1")
	if err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if !got.AcceptSelfSigned || !got.RedisPlaintext {
		t.Fatalf("switches = %v/%v, want both on", got.AcceptSelfSigned, got.RedisPlaintext)
	}

	// A replace without them turns them off.
	if err := s.SaveGrant(ctx, sampleGrant(uid, "c1")); err != nil {
		t.Fatalf("SaveGrant replace: %v", err)
	}

	if got, err = s.GrantFor(ctx, uid, "c1"); err != nil {
		t.Fatalf("GrantFor: %v", err)
	}

	if got.AcceptSelfSigned || got.RedisPlaintext {
		t.Fatalf("switches after replace = %v/%v, want both off", got.AcceptSelfSigned, got.RedisPlaintext)
	}
}

// The store refuses a relaxation that has no engine switch behind it: the
// database's own CHECKs, not only the selection page, keep the pair valid.
func TestSaveGrant_TLSRelaxNeedsItsEngine(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "u-tls-relax-orphan")

	for name, mutate := range map[string]func(*grants.Grant){
		"plaintext without redis":    func(g *grants.Grant) { g.RedisPlaintext = true },
		"self-signed without sql db": func(g *grants.Grant) { g.AcceptSelfSigned = true },
	} {
		g := sampleGrant(uid, "c-"+name)
		mutate(&g)

		if err := s.SaveGrant(ctx, g); err == nil {
			t.Fatalf("%s: SaveGrant accepted it", name)
		}
	}
}
