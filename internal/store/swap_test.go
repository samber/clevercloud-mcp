package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

// concurrentSignIns is how many sign-ins of one user race to store a token.
const concurrentSignIns = 8

// Every token a sign-in replaced must come back to exactly one caller, so it
// can be revoked: a read-then-save would hand the same previous token to two
// callers and lose the one stored in between.
func TestSwapCleverToken_EachReplacedTokenReturnedOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "user_swap")

	if err := s.SaveCleverToken(ctx, uid, CleverToken{Token: "tok-initial", Secret: "s"}); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		replaced = map[string]int{}
		wg       sync.WaitGroup
	)

	for i := range concurrentSignIns {
		wg.Go(func() {
			prev, prevErr, err := s.SwapCleverToken(ctx, uid, CleverToken{Token: fmt.Sprintf("tok-%d", i), Secret: "s"})
			if err != nil || prevErr != nil {
				t.Errorf("SwapCleverToken: %v, %v", prevErr, err)
				return
			}

			mu.Lock()
			replaced[prev.Token]++
			mu.Unlock()
		})
	}

	wg.Wait()

	final, err := s.CleverToken(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}

	all := []string{"tok-initial"}
	for i := range concurrentSignIns {
		all = append(all, fmt.Sprintf("tok-%d", i))
	}

	for _, tok := range all {
		want := 1
		if tok == final.Token {
			want = 0
		}

		if replaced[tok] != want {
			t.Errorf("token %s returned as replaced %d times, want %d (all: %v)", tok, replaced[tok], want, replaced)
		}
	}
}

func TestSwapCleverToken_NoPreviousReturnsZero(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "user_swap_first")

	prev, prevErr, err := s.SwapCleverToken(ctx, uid, CleverToken{Token: "t", Secret: "s"})
	if err != nil || prevErr != nil || prev != (CleverToken{}) {
		t.Fatalf("SwapCleverToken = %+v, %v, %v; want zero, nil, nil", prev, prevErr, err)
	}
}

func TestMigrations_GrantItemsIndexedByClient(t *testing.T) {
	t.Parallel()

	s := openTemp(t)

	var n int
	if err := s.db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM pragma_index_list('grant_items') WHERE name = 'grant_items_client_id'`).Scan(&n); err != nil {
		t.Fatal(err)
	}

	if n != 1 {
		t.Fatalf("grant_items_client_id index count = %d, want 1", n)
	}
}

func TestDeleteUserIfToken(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	uid := newGrantUser(t, s, "user_guard")

	if err := s.SaveCleverToken(ctx, uid, CleverToken{Token: "current", Secret: "s"}); err != nil {
		t.Fatal(err)
	}

	stale := "replaced"
	if deleted, err := s.DeleteUserIfToken(ctx, uid, &stale); err != nil || deleted {
		t.Fatalf("stale token: deleted = %v, %v; want false, nil", deleted, err)
	}

	current := "current"
	if deleted, err := s.DeleteUserIfToken(ctx, uid, &current); err != nil || !deleted {
		t.Fatalf("current token: deleted = %v, %v; want true, nil", deleted, err)
	}

	if deleted, err := s.DeleteUserIfToken(ctx, uid, &current); err != nil || deleted {
		t.Fatalf("absent user: deleted = %v, %v; want false, nil", deleted, err)
	}
}
