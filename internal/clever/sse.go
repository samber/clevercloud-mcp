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
	// maxLogEvents is the hard ceiling on events one log read returns: a tool
	// result this long already fills a useful share of an assistant's context.
	maxLogEvents = 500
	// maxLogBytes is the hard ceiling on stream bytes one log read consumes,
	// whatever the caller asks: it bounds memory and the size of a tool result.
	maxLogBytes = 256 * 1024

	// endOfStream is the event Clever Cloud sends when a log stream is complete
	// (limit, until or timeout reached).
	endOfStream = "END_OF_STREAM"

	// sseReadBufferSize is the bufio buffer: lines longer than it are
	// accumulated in pieces, bounded by the byte cap.
	sseReadBufferSize = 4096
	// byteOrderMark may start a UTF-8 stream; the SSE format says to drop it.
	byteOrderMark = "\xef\xbb\xbf"
)

// SSEEvent is one dispatched Server-Sent Event.
type SSEEvent struct {
	ID, Event, Data string
}

// sseResult carries the outcome of the reading goroutine.
type sseResult struct {
	events []SSEEvent
	more   bool
	lastID string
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
// Memory is bounded by maxBytes plus one buffer, even for a single endless line.
//
// Cancellation: the read runs in a goroutine and ReadSSE returns ctx.Err() as
// soon as ctx is done, even while r blocks. The goroutine ends when r returns,
// so the caller must close the underlying body after ReadSSE returns (StreamSSE
// does, and a request bound to ctx unblocks on its own). On cancellation no
// events are returned.
func ReadSSE(ctx context.Context, r io.Reader, maxEvents, maxBytes int) (events []SSEEvent, more bool, lastID string, err error) {
	if maxEvents <= 0 || maxBytes <= 0 {
		return nil, false, "", errors.New("clever: ReadSSE needs positive maxEvents and maxBytes")
	}

	if err := ctx.Err(); err != nil {
		return nil, false, "", fmt.Errorf("read event stream: %w", err)
	}

	done := make(chan sseResult, 1) // buffered: the goroutine never blocks on a cancelled caller.

	go func() { done <- readSSE(ctx, r, maxEvents, maxBytes) }()

	select {
	case res := <-done:
		return res.events, res.more, res.lastID, res.err
	case <-ctx.Done():
		return nil, false, "", fmt.Errorf("read event stream: %w", ctx.Err())
	}
}

// sseParser accumulates the fields of the event being read.
type sseParser struct {
	eventName  string
	data       []string
	currentID  string
	hasContent bool
}

// feed consumes one line. It returns the event to dispatch when the line is the
// blank one ending an event (nil otherwise).
func (p *sseParser) feed(line string) *SSEEvent {
	if line == "" {
		if !p.hasContent {
			return nil
		}

		ev := &SSEEvent{ID: p.currentID, Event: p.eventName, Data: strings.Join(p.data, "\n")}
		p.eventName, p.data, p.hasContent = "", nil, false

		return ev
	}

	if strings.HasPrefix(line, ":") {
		return nil
	}

	field, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")

	switch field {
	case "event":
		p.eventName, p.hasContent = value, true
	case "data":
		p.data, p.hasContent = append(p.data, value), true
	case "id":
		// An id holding NUL is ignored, per the SSE format.
		if !strings.ContainsRune(value, 0) {
			p.currentID = value
		}
	}

	return nil
}

func readSSE(ctx context.Context, r io.Reader, maxEvents, maxBytes int) sseResult {
	limited := &io.LimitedReader{R: r, N: int64(maxBytes)}
	br := bufio.NewReaderSize(limited, sseReadBufferSize)

	var (
		res    sseResult
		parser sseParser
		first  = true
	)

	for {
		if err := ctx.Err(); err != nil {
			res.err = fmt.Errorf("read event stream: %w", err)

			return res
		}

		line, err := readLine(br)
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

		if first {
			line, first = strings.TrimPrefix(line, byteOrderMark), false
		}

		ev := parser.feed(line)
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
// longer than the buffer is assembled from pieces; the caller's byte cap bounds
// its size because the reader underneath is limited. A last line without a
// terminator is reported as io.EOF (the event it belongs to is incomplete).
func readLine(br *bufio.Reader) (string, error) {
	var acc []byte

	for {
		chunk, err := br.ReadSlice('\n')
		acc = append(acc, chunk...)

		switch {
		case err == nil:
			acc = bytes.TrimSuffix(acc, []byte("\n"))

			return string(bytes.TrimSuffix(acc, []byte("\r"))), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return "", err
		}
	}
}
