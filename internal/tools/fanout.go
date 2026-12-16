package tools

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	// fanOutBudget is the time a fan-out call (search_logs, health_report) may keep
	// starting new applications. MCP clients commonly give up on a request after
	// 60 seconds, so the call stops starting work with margin to answer; what it
	// did not reach comes back as remaining ids, never as a timeout.
	fanOutBudget = 50 * time.Second
	// logReadReserve is the time one application of search_logs may still need once
	// started: a log read ends at Clever Cloud's stream timeout (20 s), and the
	// environment reads before it are plain requests.
	logReadReserve = 20 * time.Second
	// healthReadReserve is the same for one application of health_report: three
	// plain requests, each normally far under a second.
	healthReadReserve = 10 * time.Second
)

// clock returns the current time; tests replace Deps.now.
func (d Deps) clock() time.Time {
	if d.now == nil {
		return time.Now()
	}

	return d.now()
}

// fanOutTimer decides, before each application, whether a call still has time to
// start it. The first application always starts.
type fanOutTimer struct {
	now     func() time.Time
	started time.Time
}

func newFanOutTimer(now func() time.Time) fanOutTimer {
	return fanOutTimer{now: now, started: now()}
}

// canStart reports whether an application needing up to reserve fits the budget.
func (f fanOutTimer) canStart(reserve time.Duration) bool {
	return f.now().Sub(f.started)+reserve <= fanOutBudget
}

// runFanOut runs fn for the indexes 0 to n-1 one after the other and returns the
// results of those it started and how many that is. It stops starting new items
// when the time budget cannot hold another, when ctx ends, or when fn returns an
// error (an error that no later item could avoid). It starts no goroutine.
func runFanOut[T any](ctx context.Context, timer fanOutTimer, reserve time.Duration, n int, fn func(i int) (T, error)) ([]T, error) {
	results := make([]T, 0, n)

	for i := range n {
		if err := ctx.Err(); err != nil {
			return results, err
		}

		if !timer.canStart(reserve) {
			break
		}

		res, err := fn(i)
		if err != nil {
			return results, err
		}

		results = append(results, res)
	}

	return results, nil
}

// failedIndexes renders "item 2" or "items 1, 3" for a summary line.
func failedIndexes(failed []int) string {
	noun := "item"
	if len(failed) > 1 {
		noun = "items"
	}

	parts := make([]string, 0, len(failed))
	for _, i := range failed {
		parts = append(parts, strconv.Itoa(i))
	}

	return noun + " " + strings.Join(parts, ", ")
}

// callLevelError reports whether err ends a whole fan-out call instead of one
// item: the same cause would refuse every later item (organisation refused,
// access expired) or the call itself is over (canceled, rate limited).
func callLevelError(err error) bool {
	te, ok := errors.AsType[*toolError](mapError(err, false))
	if !ok {
		return true
	}

	return te.canceled || te.rateKind != "" || te.msg == msgReconnect || te.msg == msgNotGrantedOrg
}
