package tools

import (
	"slices"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/obs"
)

// TestMetricVocabularyMatchesObs keeps the status and rate-kind strings of this
// package equal to the label values obs lists and docs/self-hosting.md
// documents.
func TestMetricVocabularyMatchesObs(t *testing.T) {
	t.Parallel()

	statuses := []string{statusOK, statusError, statusRateLimited, statusCanceled, statusInvalidInput, statusRefused}
	if !slices.Equal(slices.Sorted(slices.Values(statuses)), slices.Sorted(slices.Values(obs.ToolStatuses))) {
		t.Errorf("tool statuses %v differ from obs.ToolStatuses %v", statuses, obs.ToolStatuses)
	}

	kinds := []string{rateKindRead, rateKindWrite, rateKindGlobal, rateKindUpstream}
	if !slices.Equal(slices.Sorted(slices.Values(kinds)), slices.Sorted(slices.Values(obs.RateKinds))) {
		t.Errorf("rate kinds %v differ from obs.RateKinds %v", kinds, obs.RateKinds)
	}
}
