package clever

import (
	"context"
	"strings"
	"testing"
)

// The documented caps (docs/security.md, CLAUDE.md): changing one is a decision
// the docs follow.
func TestLogCapsMatchTheDocumentedNumbers(t *testing.T) {
	t.Parallel()

	const (
		wantEvents     = 1000
		wantBytes      = 1 << 20
		wantEventBytes = 64 << 10
	)

	if maxLogEvents != wantEvents || maxLogBytes != wantBytes || maxLogEventBytes != wantEventBytes {
		t.Errorf("caps are %d events, %d bytes, %d bytes per event; docs say %d, %d, %d",
			maxLogEvents, maxLogBytes, maxLogEventBytes, wantEvents, wantBytes, wantEventBytes)
	}
}

// streamOfSize is events of one KiB each, then a comment line that brings the
// stream to exactly total bytes.
func streamOfSize(total int) string {
	const eventBytes = 1024

	event := "data: " + strings.Repeat("e", eventBytes-len("data: ")-len("\n\n")) + "\n\n"

	var b strings.Builder

	for b.Len()+eventBytes+len(":\n") <= total {
		b.WriteString(event)
	}

	if pad := total - b.Len(); pad > 0 {
		b.WriteString(":" + strings.Repeat("p", pad-len(":\n")) + "\n")
	}

	return b.String()
}

// The stream cap is exact: a stream of cap-1 bytes ends on its own, one of cap
// bytes or more is cut at cap and reported as more.
func TestReadSSE_StreamByteCapBoundary(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		total    int
		wantMore bool
		wantRead int
	}{
		{"cap-1", maxLogBytes - 1, false, maxLogBytes - 1},
		{"cap", maxLogBytes, true, maxLogBytes},
		{"cap+1", maxLogBytes + 1, true, maxLogBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			in := streamOfSize(tc.total)
			if len(in) != tc.total {
				t.Fatalf("fixture is %d bytes, want %d", len(in), tc.total)
			}

			_, more, _, stats, err := ReadSSEStats(context.Background(), strings.NewReader(in), maxLogEvents*10, maxLogBytes, maxLogEventBytes)
			if err != nil {
				t.Fatal(err)
			}

			if more != tc.wantMore || stats.BytesRead != tc.wantRead {
				t.Errorf("more=%v BytesRead=%d, want %v and %d", more, stats.BytesRead, tc.wantMore, tc.wantRead)
			}
		})
	}
}

// The event cap is exact too: maxLogEvents events end the read with more.
func TestReadSSE_EventCountCapBoundary(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		events   int
		wantMore bool
	}{
		{"cap-1", maxLogEvents - 1, false},
		{"cap", maxLogEvents, true},
		{"cap+1", maxLogEvents + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			in := strings.Repeat("data: x\n\n", tc.events)

			events, more, _, err := ReadSSE(context.Background(), strings.NewReader(in), maxLogEvents, maxLogBytes)
			if err != nil {
				t.Fatal(err)
			}

			if want := min(tc.events, maxLogEvents); len(events) != want || more != tc.wantMore {
				t.Errorf("%d events, more=%v, want %d and %v", len(events), more, want, tc.wantMore)
			}
		})
	}
}
