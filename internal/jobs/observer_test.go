package jobs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/obs"
	"github.com/samber/clevercloud-mcp/internal/store"
)

// recorder keeps what the jobs report.
type recorder struct {
	runs    []string
	purged  map[string]int
	census  store.Census
	censusN int
}

func newRecorder() *recorder { return &recorder{purged: map[string]int{}} }

func (r *recorder) JobRun(job string, err error) {
	result := obs.JobOK
	if err != nil {
		result = obs.JobError
	}

	r.runs = append(r.runs, job+":"+result)
}

func (r *recorder) Purged(kind string, n int) { r.purged[kind] += n }

func (r *recorder) Census(c store.Census) {
	r.census = c
	r.censusN++
}

func TestRunner_ReportsCensus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newFixture(t)

	if err := f.st.SaveGrant(ctx, grants.Grant{
		UserID: f.withToken.ID, ClientID: testClientID, Access: grants.AccessRead,
		OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll,
	}); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	rec := newRecorder()
	r := &runner{obs: rec}
	r.census(ctx, f.st, time.Now)

	if rec.censusN != 1 {
		t.Fatalf("census reported %d times, want 1", rec.censusN)
	}

	// Two fixture users, one DCR client, one grant, both users seen just now.
	if want := (store.Census{Users: 2, ClientsDCR: 1, Connections: 1, ActiveHour: 2, ActiveDay: 2}); rec.census != want {
		t.Errorf("census = %v, want %v", rec.census, want)
	}

	if !slices.Equal(rec.runs, []string{obs.JobCensus + ":" + obs.JobOK}) {
		t.Errorf("runs = %v", rec.runs)
	}
}

func TestRunner_ReportsCleanupAndPurge(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newFixture(t)

	// A client that never got a token and is older than a day at this clock is
	// purged; users, seen now, stay.
	later := func() time.Time { return time.Now().Add(2 * neverUsedClientWindow) }

	rec := newRecorder()
	r := &runner{obs: rec}

	r.cleanup(ctx, f.auth, later)
	r.purge(ctx, f.st, f.auth, f.rv, later)

	want := []string{obs.JobCleanup + ":" + obs.JobOK, obs.JobPurge + ":" + obs.JobOK}
	if !slices.Equal(rec.runs, want) {
		t.Errorf("runs = %v, want %v", rec.runs, want)
	}

	if rec.purged[obs.PurgedClients] != 1 {
		t.Errorf("purged clients = %d, want 1", rec.purged[obs.PurgedClients])
	}

	if rec.purged[obs.PurgedUsers] != 0 {
		t.Errorf("purged users = %d, want 0 (users are active)", rec.purged[obs.PurgedUsers])
	}
}

func TestRunner_PurgesInactiveUsersAndCountsThem(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newFixture(t)

	rec := newRecorder()
	r := &runner{obs: rec}

	// At this clock both users have been inactive for over 180 days.
	later := func() time.Time { return time.Now().Add(2 * inactivityWindow) }

	r.purge(ctx, f.st, f.auth, f.rv, later)

	if rec.purged[obs.PurgedUsers] != 2 {
		t.Errorf("purged users = %d, want 2", rec.purged[obs.PurgedUsers])
	}
}

func TestRunner_FailedJobCountsAsError(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	// A closed store fails every query.
	if err := f.st.Close(); err != nil && !errors.Is(err, context.Canceled) {
		t.Logf("close: %v", err)
	}

	rec := newRecorder()
	r := &runner{obs: rec}
	r.census(context.Background(), f.st, time.Now)

	if !slices.Equal(rec.runs, []string{obs.JobCensus + ":" + obs.JobError}) {
		t.Errorf("runs = %v, want one failed census", rec.runs)
	}

	if rec.censusN != 0 {
		t.Error("a failed census still reported counts")
	}
}
