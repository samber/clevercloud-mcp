package clever

import (
	"context"
	"io"
	"runtime"
	"strings"
	"testing"
)

const (
	// smallEventCap makes the boundary tests short; the logic is the same as with
	// maxLogEventBytes.
	smallEventCap = 100
	// dataPrefix is the field name and separator the parser counts with the value.
	dataPrefix = "data: "
	// followingEvent proves the stream is still read after a skipped event.
	followingEvent = "id: 2\ndata: ok\n\n"
)

// eventOfSize returns one data event that takes exactly size bytes in the
// parser's count (the line and its newline); the blank line ends it.
func eventOfSize(size int) string {
	return dataPrefix + strings.Repeat("x", size-len(dataPrefix)-1) + "\n\n"
}

func TestReadSSEStats_EventCapBoundary(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		size        int
		wantKept    bool
		wantDropped int
	}{
		{"cap-1 is kept", smallEventCap - 1, true, 0},
		{"cap is kept", smallEventCap, true, 0},
		{"cap+1 is skipped", smallEventCap + 1, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			in := "id: 1\n" + eventOfSize(tc.size) + followingEvent

			events, more, lastID, stats, err := ReadSSEStats(context.Background(), strings.NewReader(in), 10, 1<<20, smallEventCap)
			if err != nil {
				t.Fatal(err)
			}

			wantEvents := 1
			if tc.wantKept {
				wantEvents = 2
			}

			if len(events) != wantEvents || stats.Dropped != tc.wantDropped || more {
				t.Fatalf("events=%d dropped=%d more=%v, want %d events, %d dropped", len(events), stats.Dropped, more, wantEvents, tc.wantDropped)
			}

			// The last event always survives, and the skipped one still moves lastID past it.
			if got := events[len(events)-1]; got.Data != "ok" || lastID != "2" {
				t.Fatalf("last event %+v, lastID %q", got, lastID)
			}
		})
	}
}

// Lines that are each small but add up to more than the cap are one oversized
// event.
func TestReadSSEStats_ManyLinesOfOneEventAddUp(t *testing.T) {
	t.Parallel()

	line := dataPrefix + strings.Repeat("x", 60) + "\n"
	in := "id: 1\n" + line + line + "\n" + followingEvent

	events, _, lastID, stats, err := ReadSSEStats(context.Background(), strings.NewReader(in), 10, 1<<20, smallEventCap)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 1 || stats.Dropped != 1 || lastID != "2" {
		t.Fatalf("events=%+v dropped=%d lastID=%q", events, stats.Dropped, lastID)
	}
}

// An event name is held too: a huge one is skipped like a huge data line.
func TestReadSSEStats_HugeEventNameIsSkipped(t *testing.T) {
	t.Parallel()

	in := "id: 1\nevent: " + strings.Repeat("n", 5*smallEventCap) + "\ndata: a\n\n" + followingEvent

	events, _, _, stats, err := ReadSSEStats(context.Background(), strings.NewReader(in), 10, 1<<20, smallEventCap)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 1 || stats.Dropped != 1 {
		t.Fatalf("events=%+v dropped=%d", events, stats.Dropped)
	}
}

func TestReadSSEStats_BytesReadIsBoundedByTheStreamCap(t *testing.T) {
	t.Parallel()

	const maxBytes = 1000

	in := strings.Repeat("id: 1\ndata: aaaa\n\n", 200)

	_, more, _, stats, err := ReadSSEStats(context.Background(), strings.NewReader(in), 1<<20, maxBytes, smallEventCap)
	if err != nil {
		t.Fatal(err)
	}

	if !more || stats.BytesRead != maxBytes {
		t.Fatalf("more=%v BytesRead=%d, want the cap %d", more, stats.BytesRead, maxBytes)
	}
}

func TestReadSSEStats_RejectsNonPositiveEventCap(t *testing.T) {
	t.Parallel()

	if _, _, _, _, err := ReadSSEStats(context.Background(), strings.NewReader(""), 1, 1, 0); err == nil {
		t.Fatal("a zero per-event cap was accepted")
	}
}

// ReadSSE applies maxLogEventBytes: an event just over it is skipped, one just
// under it is kept.
func TestReadSSE_DefaultEventCapIsMaxLogEventBytes(t *testing.T) {
	t.Parallel()

	kept := eventOfSize(maxLogEventBytes)
	skipped := eventOfSize(maxLogEventBytes + 1)

	events, _, _, err := ReadSSE(context.Background(), strings.NewReader(kept+skipped+followingEvent), 10, 1<<22)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 2 || len(events[0].Data) != maxLogEventBytes-len(dataPrefix)-1 || events[1].Data != "ok" {
		t.Fatalf("got %d events", len(events))
	}
}

// repeatReader yields n copies of b without allocating them.
type repeatReader struct {
	b byte
	n int
}

func (r *repeatReader) Read(p []byte) (int, error) {
	if r.n == 0 {
		return 0, io.EOF
	}

	n := min(len(p), r.n)
	for i := range n {
		p[i] = r.b
	}

	r.n -= n

	return n, nil
}

// A single line of several MiB with no newline for most of it must not be
// buffered: the allocation of the whole read stays far under the line's size.
// TotalAlloc counts every allocation (garbage included), so the bound holds even
// if the line were built and dropped.
func TestReadSSEStats_MultiMiBLineStaysBounded(t *testing.T) { //nolint:paralleltest // it reads the process-wide allocation counter, which parallel tests would move
	const (
		lineBytes = 8 << 20
		// allocBound is generous: a bufio buffer, a line buffer that grows to the
		// event cap (its doublings add up to about twice the cap), the goroutine
		// and one small event. Buffering the line would take 8 MiB and more.
		allocBound = 1 << 20
		streamCap  = 16 << 20
	)

	r := io.MultiReader(strings.NewReader(dataPrefix), &repeatReader{b: 'y', n: lineBytes}, strings.NewReader("\n\n"+followingEvent))

	var before, after runtime.MemStats

	runtime.GC()
	runtime.ReadMemStats(&before)

	events, more, _, stats, err := ReadSSEStats(context.Background(), r, 10, streamCap, maxLogEventBytes)
	if err != nil {
		t.Fatal(err)
	}

	runtime.ReadMemStats(&after)

	if len(events) != 1 || events[0].Data != "ok" || stats.Dropped != 1 || more {
		t.Fatalf("events=%+v dropped=%d more=%v", events, stats.Dropped, more)
	}

	got := after.TotalAlloc - before.TotalAlloc
	t.Logf("a %d byte line allocated %d bytes", lineBytes, got)

	if got > allocBound {
		t.Fatalf("a %d byte line allocated %d bytes, bound %d", lineBytes, got, allocBound)
	}
}
