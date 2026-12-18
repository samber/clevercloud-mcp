package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// This file bounds what the three log tools (get_logs, get_deployment_logs,
// search_logs) hold in memory and send back: a byte budget for the lines of one
// answer, and a process-wide limit on log reads in flight. The stream bytes one
// read holds are bounded in the clever package (maxLogBytes, maxLogEventBytes).

const (
	// maxLogResponseBytes caps the tool result of a log call, counting both
	// copies of it: the JSON text block and the structured content carry the same
	// answer, so the wire holds it twice. 128 KiB is about 32 000 tokens of lines
	// at most, a fair share of a context window, and above a default answer
	// (100 lines of plain text weigh near 30 KB, 60 KB as a pair).
	maxLogResponseBytes = 128 * 1024
	// logResponseCopies is how many times the wire carries one answer.
	logResponseCopies = 2
	// logResponseEnvelopeBytes is kept out of the line budget for what is not a
	// line: ids, the note, counters and the per-application fields of a search.
	logResponseEnvelopeBytes = 4 * 1024
	// logLinesBudgetBytes is the JSON size the lines of one answer may add up to.
	logLinesBudgetBytes = maxLogResponseBytes/logResponseCopies - logResponseEnvelopeBytes

	// maxConcurrentLogReads is the number of log calls that run at once in the
	// process. One call holds its stream cap (1 MiB) in raw text plus the copies
	// parsing makes of it, about 3 MiB at the peak (see docs/security.md), so 8
	// calls keep the process near 24 MiB whatever the number of users.
	maxConcurrentLogReads = 8
	// logSlotWait is how long a call waits for a free slot before it is refused
	// with a retry: short enough to answer inside the client's timeout, long
	// enough to ride out the end of a read (most take under a second).
	logSlotWait = 3 * time.Second
)

// msgLogsBusy answers a log call that found every read slot taken for logSlotWait.
// It sends nothing upstream and is safe to repeat.
var msgLogsBusy = fmt.Sprintf(
	"log reads are busy: %d other log calls are running and none finished in %s; retry in a few seconds, with a smaller window or a filter",
	maxConcurrentLogReads, logSlotWait)

// lineBudget is the JSON bytes the lines of one answer may still take.
type lineBudget struct{ remaining int }

func newLineBudget() *lineBudget { return &lineBudget{remaining: logLinesBudgetBytes} }

// take spends the wire size of item and reports whether it fit. A line that does
// not fit leaves the budget as it was.
func (b *lineBudget) take(item logLineItem) bool {
	size := lineWireSize(item)
	if size > b.remaining {
		return false
	}

	b.remaining -= size

	return true
}

// lineWireSize is the bytes one line takes in the JSON answer (its object and
// the comma after it).
func lineWireSize(item logLineItem) int {
	data, err := json.Marshal(item)
	if err != nil {
		// Strings always marshal; if one ever did not, count it as the whole budget so
		// it is never sent.
		return maxLogResponseBytes
	}

	return len(data) + 1
}

// slotGate bounds a kind of call running at once in the process: the log reads
// and the database connections. A nil gate admits every call (tests that build a
// bare Server).
type slotGate struct {
	slots chan struct{}
	// wait is how long a call waits for a slot; busy is the refusal it gets then.
	wait time.Duration
	busy string
	// after returns a channel that fires once d has passed; time.After in
	// production, a fake in tests so no test sleeps.
	after func(d time.Duration) <-chan time.Time
}

// logGate is the gate of the log reads.
type logGate = slotGate

func newLogGate(n int, after func(time.Duration) <-chan time.Time) *logGate {
	return newSlotGate(n, logSlotWait, msgLogsBusy, after)
}

func newSlotGate(n int, wait time.Duration, busy string, after func(time.Duration) <-chan time.Time) *slotGate {
	return &slotGate{slots: make(chan struct{}, n), wait: wait, busy: busy, after: after}
}

// acquire takes a slot, waiting up to the gate's wait. The returned function
// frees it and must be called exactly once. It returns the gate's busy message
// when no slot freed in time, and the context's error when ctx ended first; no
// goroutine outlives the call.
func (g *slotGate) acquire(ctx context.Context) (release func(), err error) {
	if g == nil {
		return func() {}, nil
	}

	// A free slot is taken at once, even when ctx is already done: the caller then
	// meets the cancellation at its first request.
	select {
	case g.slots <- struct{}{}:
		return g.release, nil
	default:
	}

	select {
	case g.slots <- struct{}{}:
		return g.release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-g.after(g.wait):
		return nil, newToolError(g.busy)
	}
}

func (g *slotGate) release() { <-g.slots }

// acquireLog takes a log gate slot and records the wait's outcome: the slot in
// use while held, a refusal when no slot freed in time. A caller whose context
// ended is not a refusal.
func (s *Server) acquireLog(ctx context.Context) (release func(), err error) {
	free, err := s.logs.acquire(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.deps.Metrics.LogReadRefused()
		}

		return nil, err
	}

	s.deps.Metrics.LogReadStart()

	return func() {
		free()
		s.deps.Metrics.LogReadEnd()
	}, nil
}
