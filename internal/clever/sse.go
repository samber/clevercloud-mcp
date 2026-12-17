package clever

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// maxLogEvents is the hard ceiling on events one log read returns: a filtered
	// read scans this many lines for matches, and the tools cut what they show.
	maxLogEvents = 1000
	// maxLogBytes is the hard ceiling on stream bytes one log read consumes,
	// whatever the caller asks: it bounds the raw text one call holds (a few MiB
	// at the worst, with the copies parsing and scrubbing make).
	maxLogBytes = 1024 * 1024
	// maxLogEventBytes is the hard ceiling on the bytes held for one event (its
	// lines and field values): a longer event is skipped whole and counted, never
	// buffered. It is skipped, not cut, because a cut before the caller's scrub
	// could keep the head of a secret no scrub variant matches. 64 KiB holds any
	// real log line (stack traces, JSON payloads) and is a sixteenth of the stream
	// cap, so one line cannot fill a read on its own.
	maxLogEventBytes = 64 * 1024

	// endOfStream is the event Clever Cloud sends when a log stream is complete
	// (limit, until or timeout reached).
	endOfStream = "END_OF_STREAM"

	// sseReadBufferSize is the bufio buffer: lines longer than it are
	// accumulated in pieces, bounded by the per-event cap.
	sseReadBufferSize = 4096
	// byteOrderMark may start a UTF-8 stream; the SSE format says to drop it.
	byteOrderMark = "\xef\xbb\xbf"
	// lineTerminatorBytes is the room a "\r\n" takes beyond a line's text.
	lineTerminatorBytes = 2
)

// MaxLogEventBytes is maxLogEventBytes for callers that size their own budgets
// around it.
const MaxLogEventBytes = maxLogEventBytes

// SSEEvent is one dispatched Server-Sent Event.
type SSEEvent struct {
	ID, Event, Data string
}

// SSEStats describes what one read consumed.
type SSEStats struct {
	// BytesRead is what the read took from the stream, read-ahead included.
	BytesRead int
	// Dropped counts the events skipped because they held more than the
	// per-event byte cap. Their ids still advance the last id.
	Dropped int
}

// sseResult carries the outcome of the reading goroutine.
type sseResult struct {
	events []SSEEvent
	more   bool
	lastID string
	stats  SSEStats
	err    error
}

// ReadSSE parses a Server-Sent Events stream (id, event and data fields, comment
// lines, a blank line dispatching an event; multi-line data is joined with "\n").
//
// It returns when the stream ends (EOF, or an END_OF_STREAM event, which is not
// included in events: more is false), or when maxEvents events were dispatched
// or maxBytes bytes were read from r (more is true: the stream may hold more;
// resume with Last-Event-ID set to lastID). When the byte cap falls inside an
// event, that event is incomplete and dropped, so lastID always names the last
// complete event. A stream that ends exactly at the byte cap is reported as
// more: a probe read could block on a live stream.
//
// Memory is bounded by maxBytes plus one buffer, even for a single endless line;
// an event of more than maxLogEventBytes is skipped (see ReadSSEStats).
//
// Cancellation: the read runs in a goroutine and ReadSSE returns ctx.Err() as
// soon as ctx is done, even while r blocks. The goroutine ends when r returns,
// so the caller must close the underlying body after ReadSSE returns (StreamSSE
// does, and a request bound to ctx unblocks on its own). On cancellation no
// events are returned.
func ReadSSE(ctx context.Context, r io.Reader, maxEvents, maxBytes int) (events []SSEEvent, more bool, lastID string, err error) {
	events, more, lastID, _, err = ReadSSEStats(ctx, r, maxEvents, maxBytes, maxLogEventBytes)

	return events, more, lastID, err
}

// ReadSSEStats is ReadSSE with a per-event byte cap and the read's stats. An
// event whose lines and field values add up to more than maxEventBytes is not
// returned, and no more than maxEventBytes of it (plus one read buffer) is ever
// held: the rest of it is read and discarded.
func ReadSSEStats(ctx context.Context, r io.Reader, maxEvents, maxBytes, maxEventBytes int) (events []SSEEvent, more bool, lastID string, stats SSEStats, err error) {
	if maxEvents <= 0 || maxBytes <= 0 || maxEventBytes <= 0 {
		return nil, false, "", SSEStats{}, errors.New("clever: ReadSSE needs positive maxEvents, maxBytes and maxEventBytes")
	}

	if err := ctx.Err(); err != nil {
		return nil, false, "", SSEStats{}, fmt.Errorf("read event stream: %w", err)
	}

	done := make(chan sseResult, 1) // buffered: the goroutine never blocks on a cancelled caller.

	go func() { done <- readSSE(ctx, r, maxEvents, maxBytes, maxEventBytes) }()

	select {
	case res := <-done:
		return res.events, res.more, res.lastID, res.stats, res.err
	case <-ctx.Done():
		return nil, false, "", SSEStats{}, fmt.Errorf("read event stream: %w", ctx.Err())
	}
}

// sseParser accumulates the fields of the event being read.
type sseParser struct {
	eventName  string
	data       []string
	currentID  string
	hasContent bool
	// size is the bytes held for the current event; overflow marks an event that
	// went over maxEvent, of which nothing more is kept.
	size     int
	overflow bool
	maxEvent int
}

// feed consumes one line. It returns the event to dispatch when the line is the
// blank one ending an event (nil otherwise), or dropped=true when that event was
// over the per-event cap and is discarded.
func (p *sseParser) feed(line string) (ev *SSEEvent, dropped bool) {
	if line == "" {
		return p.dispatch()
	}

	if strings.HasPrefix(line, ":") {
		return nil, false
	}

	field, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")

	switch field {
	case "event":
		p.hasContent = true

		if p.fits(line) {
			p.eventName = value
		}
	case "data":
		p.hasContent = true

		if p.fits(line) {
			p.data = append(p.data, value)
		}
	case "id":
		// An id holding NUL is ignored, per the SSE format.
		if !strings.ContainsRune(value, 0) {
			p.currentID = value
		}
	}

	return nil, false
}

// fits accounts for line, and its newline, in the event's size: an event holds at
// most maxEvent bytes of lines. When line would not fit, the event is marked
// overflowed and nothing more of it is kept.
func (p *sseParser) fits(line string) bool {
	if p.overflow || p.size+len(line)+1 > p.maxEvent {
		p.overflow = true

		return false
	}

	p.size += len(line) + 1

	return true
}

// markOversize records a line too long to hold: its event is dropped at the next
// blank line.
func (p *sseParser) markOversize() {
	p.hasContent, p.overflow = true, true
}

// dispatch ends the current event.
func (p *sseParser) dispatch() (ev *SSEEvent, dropped bool) {
	if !p.hasContent {
		return nil, false
	}

	ev = &SSEEvent{ID: p.currentID, Event: p.eventName, Data: strings.Join(p.data, "\n")}
	dropped = p.overflow
	p.eventName, p.data, p.hasContent, p.size, p.overflow = "", nil, false, 0, false

	if dropped {
		return nil, true
	}

	return ev, false
}

func readSSE(ctx context.Context, r io.Reader, maxEvents, maxBytes, maxEventBytes int) (res sseResult) {
	limited := &io.LimitedReader{R: r, N: int64(maxBytes)}
	br := bufio.NewReaderSize(limited, sseReadBufferSize)

	var (
		parser = sseParser{maxEvent: maxEventBytes}
		first  = true
	)

	// A named result: the deferred write reaches the value the caller gets.
	defer func() { res.stats.BytesRead = maxBytes - int(limited.N) }()

	for {
		if err := ctx.Err(); err != nil {
			res.err = fmt.Errorf("read event stream: %w", err)

			return res
		}

		line, oversize, err := readLine(br, maxEventBytes)
		if err != nil {
			switch {
			case !errors.Is(err, io.EOF):
				res.err = fmt.Errorf("read event stream: %w", stripURL(err))
			case limited.N == 0:
				// The byte cap ended the read, not the stream.
				res.more = true
			}

			return res
		}

		if oversize {
			parser.markOversize()

			continue
		}

		if first {
			line, first = strings.TrimPrefix(line, byteOrderMark), false
		}

		ev, dropped := parser.feed(line)
		if dropped {
			res.stats.Dropped++
			// The id names the skipped event: resuming after it must not read it again.
			res.lastID = parser.currentID

			continue
		}

		if ev == nil {
			continue
		}

		if ev.Event == endOfStream {
			return res
		}

		res.events = append(res.events, *ev)
		res.lastID = ev.ID

		if len(res.events) >= maxEvents {
			res.more = true

			return res
		}
	}
}

// readLine returns one line without its terminator ("\n" or "\r\n"). A line
// longer than maxLine bytes is read to its end but not kept: it returns
// oversize=true and no text, so memory stays bounded by maxLine plus one buffer
// however long the line is (the caller's byte cap still ends the read). A last
// line without a terminator is reported as io.EOF (the event it belongs to is
// incomplete).
func readLine(br *bufio.Reader, maxLine int) (line string, oversize bool, err error) {
	var acc []byte

	for {
		chunk, err := br.ReadSlice('\n')

		if !oversize {
			if len(acc)+len(chunk) > maxLine+lineTerminatorBytes {
				oversize, acc = true, nil
			} else {
				acc = append(acc, chunk...)
			}
		}

		switch {
		case err == nil:
			if oversize {
				return "", true, nil
			}

			acc = bytes.TrimSuffix(acc, []byte("\n"))

			return string(bytes.TrimSuffix(acc, []byte("\r"))), false, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return "", false, err
		}
	}
}
