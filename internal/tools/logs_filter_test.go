package tools

import (
	"context"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	argFilter = "filter"
	argLinked = "include_linked_addons"

	// ungrantedAddonSecret is the password of a linked add-on the grant withholds.
	ungrantedAddonSecret = "r3dis-withheld-secret"

	// scrubOnlyMethod is the client method that reads linked add-on values the
	// grant withholds; only the scrub path may call it.
	scrubOnlyMethod = "LinkedAddonEnvForScrub"
)

func TestGetLogs_FilterIsNeverSentUpstreamAndNeverMatchesASecret(t *testing.T) {
	t.Parallel()

	lines := []string{"connecting with " + leakDBValue, linePlain}
	h := newHarness(t, withFixture(logsFixture(lines, nil)), withOnlyTools(toolGetLogs))

	// A guess that is part of a secret must not reveal whether the secret is in the logs.
	for _, guess := range []string{"s3cr3t", leakDBValue, "db-pass"} {
		var out obj

		h.ok(toolGetLogs, logArgs(obj{argFilter: guess}), &out)

		if n := len(list(t, out, "lines")); n != 0 {
			t.Errorf("filter %q matched %d lines: the filter sees unscrubbed text", guess, n)
		}
	}

	for _, r := range fakeOps(h, opAppLogs) {
		q, err := url.ParseQuery(r.RawQuery)
		if err != nil {
			t.Fatal(err)
		}

		if _, has := q["filter"]; has {
			t.Errorf("the filter reached Clever Cloud: %s", r.RawQuery)
		}
	}
}

func TestGetLogs_FilterKeepsHarmlessMatches(t *testing.T) {
	t.Parallel()

	lines := []string{"connecting with " + leakDBValue, linePlain, "hello", "another port line"}
	h := newHarness(t, withFixture(logsFixture(lines, nil)), withOnlyTools(toolGetLogs))

	var out obj

	h.ok(toolGetLogs, logArgs(obj{argFilter: "port"}), &out)

	got := list(t, out, "lines")
	if len(got) != 2 || asString(got[0]["message"]) != linePlain || asString(got[1]["message"]) != "another port line" {
		t.Fatalf("lines = %v", got)
	}

	// The scrubbed marker is ordinary text to match.
	h.ok(toolGetLogs, logArgs(obj{argFilter: "with " + maskedValue}), &out)

	if got := list(t, out, "lines"); len(got) != 1 {
		t.Errorf("filter on the marker: lines = %v", got)
	}
}

func TestGetLogs_FilterPagingFollowsTheLastReturnedMatch(t *testing.T) {
	t.Parallel()

	lines := []string{"hit one", "miss", "hit two", "miss", "hit three"}
	h := newHarness(t, withFixture(logsFixture(lines, nil)), withOnlyTools(toolGetLogs))

	var out obj

	h.ok(toolGetLogs, logArgs(obj{argFilter: "hit", argLimit: 2}), &out)

	got := list(t, out, "lines")
	if len(got) != 2 || out["more"] != true || asString(out["next_since"]) == "" {
		t.Fatalf("first page: lines %v more %v next %v", got, out["more"], out["next_since"])
	}

	// Continue from next_since: the third match, no repeat, nothing skipped.
	h.ok(toolGetLogs, logArgs(obj{argFilter: "hit", argLimit: 2, argSince: out["next_since"]}), &out)

	got = list(t, out, "lines")
	if len(got) != 1 || asString(got[0]["message"]) != "hit three" || out["more"] != false {
		t.Fatalf("second page: lines %v more %v", got, out["more"])
	}
}

func TestGetLogs_UngrantedLinkedAddonValuesAreScrubbed(t *testing.T) {
	t.Parallel()

	orgs := logsFixture([]string{"pg " + leakAddonValue, "redis " + ungrantedAddonSecret, linePlain}, nil)
	orgs[0].Apps[0].Linked = []string{addonOne, addonTwo}
	orgs[0].Addons = append(orgs[0].Addons, clevertest.Addon{ID: addonTwo, RealID: "real_2", Name: "cache", Env: map[string]string{"REDIS_PASSWORD": ungrantedAddonSecret}})

	// "Only these": the application, and no add-on at all.
	h := newHarness(t, withFixture(orgs), withGrant(onlyGrant([]string{appOne}, nil)),
		withOnlyTools(toolGetLogs, toolListAddons, toolListEnv, toolGetAddon))

	var out obj

	res := h.ok(toolGetLogs, logArgs(nil), &out)

	for _, secret := range []string{leakAddonValue, ungrantedAddonSecret} {
		if strings.Contains(resultText(res), secret) {
			t.Errorf("a withheld add-on's value leaked: %s", resultText(res))
		}
	}

	got := list(t, out, "lines")
	if len(got) != 3 || asString(got[0]["message"]) != "pg "+maskedValue || asString(got[1]["message"]) != "redis "+maskedValue {
		t.Fatalf("lines = %v", got)
	}

	// The scrub read widens nothing the tools show.
	var addons obj

	h.ok(toolListAddons, obj{argOrg: orgA}, &addons)

	if n := len(list(t, addons, "addons")); n != 0 {
		t.Errorf("list_addons shows %d add-ons under an application-only grant", n)
	}

	envRes := h.ok(toolListEnv, obj{argOrg: orgA, argApp: appOne, argLinked: true}, nil)
	if text := resultText(envRes); strings.Contains(text, addonTwo) || strings.Contains(text, addonOne) || strings.Contains(text, ungrantedAddonSecret) {
		t.Errorf("list_env shows a withheld add-on: %s", text)
	}

	if got := h.failText(toolGetAddon, obj{argOrg: orgA, argAddon: addonTwo}); got != msgNotGrantedResource {
		t.Errorf("get_addon = %q, want %q", got, msgNotGrantedResource)
	}
}

// TestLinkedAddonEnvForScrub_OnlyReachableFromScrubPath keeps the scrub-only read
// out of every tool body, and out of every other package of the module: its
// values must reach the Scrubber and nothing else.
func TestLinkedAddonEnvForScrub_OnlyReachableFromScrubPath(t *testing.T) {
	t.Parallel()

	// The module root, two levels above this package.
	root := filepath.Join("..", "..")
	allowed := map[string]bool{
		filepath.Join("internal", "tools", "logs_scrub.go"):  true, // the one caller.
		filepath.Join("internal", "clever", "userclient.go"): true, // the definition.
	}

	users, err := goFilesMentioning(root, scrubOnlyMethod)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range users {
		if !allowed[filepath.FromSlash(path)] {
			t.Errorf("%s uses %s: only the scrub path may", path, scrubOnlyMethod)
		}
	}

	if !slices.Contains(users, "internal/tools/logs_scrub.go") {
		t.Errorf("logs_scrub.go no longer calls %s: the walk proves nothing", scrubOnlyMethod)
	}
}

// goFilesMentioning lists the non-test Go files under root (slash paths)
// whose source contains needle, skipping hidden directories and the site.
func goFilesMentioning(root, needle string) ([]string, error) {
	var out []string

	fsys := os.DirFS(root)

	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "site"):
			// The site and dot directories hold no Go caller.
			return fs.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}

		src, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}

		if strings.Contains(string(src), needle) {
			out = append(out, path)
		}

		return nil
	})

	return out, err
}

func TestScrubValues_FailsLoudlyWithoutCallState(t *testing.T) {
	t.Parallel()

	s := newServer(offlineDeps(), nil)

	// No call state in the context: the cache key would have an empty user,
	// shared by every such caller.
	if _, err := s.scrubValues(context.Background(), nil, orgA, grants.KindApp, appOne); err == nil || err.Error() != msgInternal {
		t.Errorf("err = %v, want %q", err, msgInternal)
	}
}

// An until in the future would keep a Clever Cloud log stream open until that
// time when fewer lines exist: the window ends now at the latest.
func TestLogWindow_UntilNeverInTheFuture(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	cases := map[string]getLogsInput{
		"since only":   {Since: now.Add(-10 * time.Minute).Format(time.RFC3339)},
		"future until": {Since: now.Add(-time.Hour).Format(time.RFC3339), Until: now.Add(time.Hour).Format(time.RFC3339)},
	}

	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, until, err := logWindow(in, now)
			if err != nil {
				t.Fatalf("logWindow: %v", err)
			}

			if !until.Equal(now) {
				t.Fatalf("until = %v, want now %v", until, now)
			}
		})
	}

	if _, _, err := logWindow(getLogsInput{Since: now.Add(time.Minute).Format(time.RFC3339)}, now); err == nil {
		t.Fatal("a window starting in the future was accepted")
	}
}
