package clever

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

const ctxCancelDeadline = 2 * time.Second // generous bound for "returns promptly" on a loaded CI runner

func TestReadSSE_ParsesFields(t *testing.T) {
	t.Parallel()

	in := ": comment\n" +
		"id: 1\nevent: APPLICATION_LOG\ndata: {\"a\":1}\n\n" +
		"id:2\ndata: line1\ndata: line2\r\n\r\n"

	events, more, lastID, err := ReadSSE(context.Background(), strings.NewReader(in), 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	if more {
		t.Error("more = true at EOF")
	}

	if lastID != "2" {
		t.Errorf("lastID = %q", lastID)
	}

	want := []SSEEvent{
		{ID: "1", Event: "APPLICATION_LOG", Data: `{"a":1}`},
		{ID: "2", Data: "line1\nline2"},
	}

	if len(events) != len(want) {
		t.Fatalf("events = %+v, want %+v", events, want)
	}

	for i := range want {
		if events[i] != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, events[i], want[i])
		}
	}
}

func TestReadSSE_StopsAtMaxEvents(t *testing.T) {
	t.Parallel()

	in := "id: 1\ndata: a\n\nid: 2\ndata: b\n\nid: 3\ndata: c\n\n"

	events, more, lastID, err := ReadSSE(context.Background(), strings.NewReader(in), 2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 2 || !more || lastID != "2" {
		t.Fatalf("events=%d more=%v lastID=%q", len(events), more, lastID)
	}
}

func TestReadSSE_StopsAtMaxBytes(t *testing.T) {
	t.Parallel()

	in := "id: 1\ndata: aaaa\n\nid: 2\ndata: bbbb\n\nid: 3\ndata: cccc\n\n"
	firstEvent := len("id: 1\ndata: aaaa\n\n")

	// The cap falls inside the second event: it is incomplete, so it is not dispatched.
	events, more, lastID, err := ReadSSE(context.Background(), strings.NewReader(in), 100, firstEvent+5)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 1 || events[0].Data != "aaaa" {
		t.Fatalf("events = %+v", events)
	}

	if !more || lastID != "1" {
		t.Fatalf("more=%v lastID=%q", more, lastID)
	}
}

func TestReadSSE_EndOfStreamEvent(t *testing.T) {
	t.Parallel()

	in := "id: 1\ndata: a\n\nevent: END_OF_STREAM\ndata: \n\nid: 9\ndata: after\n\n"

	events, more, lastID, err := ReadSSE(context.Background(), strings.NewReader(in), 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	if more {
		t.Error("more = true after END_OF_STREAM")
	}

	if len(events) != 1 || events[0].Data != "a" || lastID != "1" {
		t.Fatalf("events=%+v lastID=%q", events, lastID)
	}
}

// endlessReader yields the same bytes forever and counts what it served.
type endlessReader struct {
	chunk []byte
	pos   int
	read  int
}

func (r *endlessReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		c := copy(p[n:], r.chunk[r.pos:])
		n += c
		r.pos = (r.pos + c) % len(r.chunk)
	}

	r.read += n

	return n, nil
}

func TestReadSSE_NeverEndingReaderReturnsAtCap(t *testing.T) {
	t.Parallel()

	const maxBytes = 4096

	r := &endlessReader{chunk: []byte("id: 1\ndata: x\n\n")}

	done := make(chan struct{})

	var (
		more bool
		err  error
	)

	go func() {
		defer close(done)

		_, more, _, err = ReadSSE(context.Background(), r, 1<<30, maxBytes)
	}()

	select {
	case <-done:
	case <-time.After(ctxCancelDeadline):
		t.Fatal("ReadSSE did not return on a never-ending reader")
	}

	if err != nil || !more {
		t.Fatalf("more=%v err=%v", more, err)
	}

	// Read-ahead of a few buffers is fine; unbounded reading is not.
	const slack = 64 * 1024
	if r.read > maxBytes+slack {
		t.Fatalf("read %d bytes for a %d byte cap", r.read, maxBytes)
	}
}

func TestReadSSE_SingleHugeLineIsCapped(t *testing.T) {
	t.Parallel()

	r := &endlessReader{chunk: []byte("data: " + strings.Repeat("y", 1000))}

	events, more, _, err := ReadSSE(context.Background(), r, 10, 2048)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 0 || !more {
		t.Fatalf("events=%d more=%v", len(events), more)
	}
}

func TestReadSSE_CtxCancel(t *testing.T) {
	t.Parallel()

	pr, pw := io.Pipe()

	defer func() {
		if err := pw.Close(); err != nil {
			t.Errorf("close pipe: %v", err)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)

	go func() {
		_, _, _, err := ReadSSE(ctx, pr, 10, 1<<20)
		done <- err
	}()

	// The reader blocks: nothing is ever written.
	time.AfterFunc(50*time.Millisecond, cancel)

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(ctxCancelDeadline):
		t.Fatal("ReadSSE ignored the cancelled context while the reader blocked")
	}
}

func TestReadSSE_RejectsNonPositiveCaps(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ events, bytes int }{{0, 10}, {10, 0}, {-1, 10}, {10, -1}} {
		if _, _, _, err := ReadSSE(context.Background(), strings.NewReader(""), tc.events, tc.bytes); err == nil {
			t.Errorf("caps %+v accepted", tc)
		}
	}
}

func TestReadSSE_ReaderErrorIsReturned(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")

	_, _, _, err := ReadSSE(context.Background(), io.MultiReader(strings.NewReader("data: a\n\n"), errReader{boom}), 10, 1<<20)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
