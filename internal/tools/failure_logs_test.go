package tools

import (
	"net/http"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
)

// Log level names as the JSON handler writes them.
const (
	levelNameInfo  = "INFO"
	levelNameWarn  = "WARN"
	levelNameError = "ERROR"
)

// itemLines returns the "tool item failed" lines of tool.
func itemLines(t *testing.T, h *harness, tool string) []map[string]any {
	t.Helper()

	var out []map[string]any

	for _, rec := range h.logs.lines(t, msgItemFailureLog) {
		if rec["tool"] == tool {
			out = append(out, rec)
		}
	}

	return out
}

// An application status whose instances read fails still answers, with the
// mapped message: the failure must reach the log too, with its status and kind.
func TestFailureLogs_PartialAnswerLogsTheFailedPart(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolGetApplicationStatus), withFixture(moreFixture()),
		withFake(clevertest.WithStatus(moreAppPath+"/instances", http.StatusInternalServerError)))

	var out obj

	h.ok(toolGetApplicationStatus, appArgs(nil), &out)

	lines := itemLines(t, h, toolGetApplicationStatus)
	if len(lines) != 1 {
		t.Fatalf("%d item lines, want 1:\n%s", len(lines), h.logs.String())
	}

	line := lines[0]
	if line["part"] != partInstances || line["error_class"] != errorClassRejected || line["clever_kind"] != "upstream" ||
		line["clever_status"] != float64(http.StatusInternalServerError) || line["level"] != levelNameError {
		t.Errorf("item line = %v", line)
	}

	if _, has := line["error"]; has {
		t.Errorf("item line carries an error text: %v", line)
	}
}

func TestFailureLogs_FailedBatchItemLogsItsIndex(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy))

	h.ok(toolRedeploy, items(item(orgA, appOne), item(orgA, missingApp)), nil)

	lines := itemLines(t, h, toolRedeploy)
	if len(lines) != 1 {
		t.Fatalf("%d item lines, want 1:\n%s", len(lines), h.logs.String())
	}

	// A 404 is an expected outcome: info, with its class.
	if lines[0]["item"] != float64(1) || lines[0]["error_class"] != errorClassNotFound || lines[0]["level"] != levelNameInfo ||
		lines[0]["clever_status"] != float64(http.StatusNotFound) {
		t.Errorf("item line = %v", lines[0])
	}
}

func TestFailureLogs_WholeCallFailureCarriesClassStatusAndKind(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withFake(clevertest.WithStatus("/v2/organisations", http.StatusBadGateway)))

	if got := h.failText(toolListOrganisations, obj{}); got != msgUpstream {
		t.Fatalf("error = %q", got)
	}

	line := toolLine(t, h.logs, toolListOrganisations)
	if line["level"] != levelNameError || line["status"] != statusError || line["error_class"] != errorClassRejected ||
		line["clever_kind"] != "upstream" || line["clever_status"] != float64(http.StatusBadGateway) {
		t.Errorf("tool call line = %v", line)
	}
}

// The Clever Cloud status and kind come right after the tool name, so a reader
// scanning failed calls sees what Clever Cloud answered before the rest.
func TestFailureLogs_ToolCallLineStartsWithToolStatusAndKind(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withFake(clevertest.WithStatus("/v2/organisations", http.StatusBadGateway)))

	h.failText(toolListOrganisations, obj{})

	var line string

	for l := range strings.SplitSeq(h.logs.String(), "\n") {
		if strings.Contains(l, `"msg":"`+msgToolCallLog+`"`) && strings.Contains(l, `"tool":"`+toolListOrganisations+`"`) {
			line = l
		}
	}

	keys := []string{`"tool":`, `"clever_status":`, `"clever_kind":`, `"user_id":`}
	last := -1

	for _, k := range keys {
		i := strings.Index(line, k)
		if i <= last {
			t.Fatalf("key %s out of order (want %v) in %s", k, keys, line)
		}

		last = i
	}
}

// Expected failures (not found, a refusal) used to log no class at all.
func TestFailureLogs_ExpectedFailuresAreClassified(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListApplications))

	if got := h.failText(toolListApplications, obj{argOrg: "orga_nope"}); got != msgNotFound {
		t.Fatalf("error = %q", got)
	}

	line := toolLine(t, h.logs, toolListApplications)
	if line["error_class"] != errorClassNotFound || line["level"] != levelNameInfo || line["status"] != statusError {
		t.Errorf("tool call line = %v", line)
	}
}

func TestFailureLogs_NeverHoldTheErrorTextAboveDebug(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolGetApplicationStatus), withFixture(moreFixture()),
		withFake(clevertest.WithStatus(moreAppPath+"/instances", http.StatusInternalServerError)))

	h.ok(toolGetApplicationStatus, appArgs(nil), nil)

	for _, rec := range h.logs.lines(t, msgItemFailureLog) {
		for k, v := range rec {
			if s, ok := v.(string); ok && strings.Contains(s, msgUpstream) {
				t.Errorf("item line holds the client message under %q: %v", k, rec)
			}
		}
	}
}

// A Cellar item the object store refuses is logged with its index and class,
// never its bucket or key.
func TestFailureLogs_CellarItemFailureLogsItsIndexAndNeverTheKey(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	s3.failKeys["denied.txt"] = http.StatusForbidden
	h := cellarHarness(t, cellarGrant(false, false, true), s3, toolDeleteObjects)

	h.ok(toolDeleteObjects, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt", bucketPhotos, "denied.txt")}), nil)

	lines := itemLines(t, h, toolDeleteObjects)
	if len(lines) != 1 {
		t.Fatalf("%d item lines, want 1:\n%s", len(lines), h.logs.String())
	}

	if lines[0]["item"] != float64(1) || lines[0]["error_class"] != errorClassForbidden || lines[0]["clever_status"] != float64(http.StatusForbidden) {
		t.Errorf("item line = %v", lines[0])
	}

	if strings.Contains(h.logs.String(), "denied.txt") {
		t.Errorf("logs hold the object key:\n%s", h.logs.String())
	}
}
