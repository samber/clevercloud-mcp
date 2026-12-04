package store

import (
	"context"
	"sync"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// tornReadAttempts is how many reads race the writer: the two-statement read
// this test guards against tore on the second read.
const tornReadAttempts = 2000

// GrantFor must return a grant some SaveGrant wrote, never the row of one save
// paired with the items of another.
func TestGrantFor_NeverTornByConcurrentSave(t *testing.T) {
	t.Parallel()

	s := openTemp(t)
	ctx := context.Background()
	uid := newGrantUser(t, s, "user_torn")

	a := grants.Grant{UserID: uid, ClientID: "c", Access: grants.AccessWrite, OrgMode: grants.ModeOnly, ResourceMode: grants.ModeAll, Orgs: []string{"orga_A"}}
	b := grants.Grant{UserID: uid, ClientID: "c", Access: grants.AccessRead, OrgMode: grants.ModeOnly, ResourceMode: grants.ModeAll, Orgs: []string{"orga_B"}}

	if err := s.SaveGrant(ctx, a); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})

	var wg sync.WaitGroup

	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}

			g := a
			if i%2 == 1 {
				g = b
			}

			if err := s.SaveGrant(ctx, g); err != nil {
				t.Error(err)
				return
			}
		}
	})

	defer func() {
		close(stop)
		wg.Wait()
	}()

	for i := range tornReadAttempts {
		g, err := s.GrantFor(ctx, uid, "c")
		if err != nil {
			t.Fatal(err)
		}

		if len(g.Orgs) != 1 {
			t.Fatalf("read %d: orgs = %v", i, g.Orgs)
		}

		if (g.Access == grants.AccessWrite) != (g.Orgs[0] == "orga_A") {
			t.Fatalf("read %d: access=%s orgs=%v: a grant nobody saved", i, g.Access, g.Orgs)
		}
	}
}

// An item of a kind this binary does not know fails the read: dropping it
// would hand the wall a grant the user never approved.
func TestGrantFor_UnknownKindFailsClosed(t *testing.T) {
	t.Parallel()

	s := openTemp(t)
	ctx := context.Background()
	uid := newGrantUser(t, s, "user_kind")

	if err := s.SaveGrant(ctx, sampleGrant(uid, "c")); err != nil {
		t.Fatal(err)
	}

	// The CHECK constraint refuses an unknown kind; switch it off to simulate a
	// row written by another version.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}

	_, err = conn.ExecContext(ctx, `PRAGMA ignore_check_constraints = ON`)
	if err == nil {
		_, err = conn.ExecContext(ctx, `INSERT INTO grant_items (user_id, client_id, kind, item_id, position, created_at)
			VALUES (?, 'c', 'cluster', 'x', 0, 0)`, uid)
	}

	if err == nil {
		_, err = conn.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`)
	}

	if cerr := conn.Close(); err == nil {
		err = cerr
	}

	if err != nil {
		t.Fatal(err)
	}

	if g, err := s.GrantFor(ctx, uid, "c"); err == nil {
		t.Fatalf("GrantFor = %+v, nil; want an error", g)
	}
}
