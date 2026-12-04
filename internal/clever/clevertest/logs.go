package clevertest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

const (
	eventApplicationLog = "APPLICATION_LOG"
	eventResourceLog    = "RESOURCE_LOG"
	eventEndOfStream    = "END_OF_STREAM"

	headerLastEventID = "Last-Event-ID"
	contentTypeSSE    = "text/event-stream"

	// endlessInterval is the gap between lines of an endless stream: short enough
	// that a test sees many lines quickly, long enough not to spin a CPU.
	endlessInterval = 2 * time.Millisecond
)

// logEpoch is the date of the first stored log line; each next line is one
// second later, so since and until have something to cut.
var logEpoch = time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)

// LineTime is the timestamp of the log line at index (0-based) in a stream.
func LineTime(index int) time.Time { return logEpoch.Add(time.Duration(index) * time.Second) }

// logWindow is what a log request asks for.
type logWindow struct {
	since, until time.Time
	hasUntil     bool
	limit        int
	hasLimit     bool
	afterID      int
}

// parseLogWindow reads since, until, limit and Last-Event-ID. since and until
// are RFC 3339; an unparsable value is an error the caller answers with 400.
func parseLogWindow(r *http.Request) (logWindow, error) {
	var w logWindow

	q := r.URL.Query()

	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return w, fmt.Errorf("since: %w", err)
		}

		w.since = t
	}

	if v := q.Get("until"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return w, fmt.Errorf("until: %w", err)
		}

		w.until, w.hasUntil = t, true
	}

	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return w, fmt.Errorf("limit %q is not a non-negative integer", v)
		}

		w.limit, w.hasLimit = n, true
	}

	// A malformed Last-Event-ID is ignored, as a browser's EventSource would send a valid one.
	if v := r.Header.Get(headerLastEventID); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			w.afterID = n
		}
	}

	return w, nil
}

// handleLogs serves the application and resource log streams.
func (c *call) handleLogs() {
	window, err := parseLogWindow(c.r)
	if err != nil {
		writeError(c.w, http.StatusBadRequest, err.Error())

		return
	}

	event := eventApplicationLog
	if c.op.Name == "resource_logs" {
		event = eventResourceLog
	}

	lines, found := c.logLines()
	if !found {
		writeError(c.w, http.StatusNotFound, "resource not found")

		return
	}

	c.s.openStreams.Add(1)
	defer c.s.openStreams.Add(-1)

	c.w.Header().Set("Content-Type", contentTypeSSE)
	c.w.Header().Set("Cache-Control", "no-cache")
	c.w.WriteHeader(http.StatusOK)

	flush := func() {
		if f, ok := c.w.(http.Flusher); ok {
			f.Flush()
		}
	}

	flush()

	emitted, next := 0, 0

	for ; next < len(lines); next++ {
		if window.hasLimit && emitted >= window.limit {
			break
		}

		if !window.selects(next) {
			continue
		}

		if !c.writeEvent(event, next, lines[next]) {
			return
		}

		emitted++

		flush()
	}

	if c.s.cfg.endlessLogs {
		c.endless(event, next, emitted, window, flush)

		return
	}

	// Ignoring the write error: the stream is over either way.
	_, _ = fmt.Fprintf(c.w, "event: %s\ndata: {}\n\n", eventEndOfStream)

	flush()
}

// selects says whether the line at index falls in the requested window.
func (w logWindow) selects(index int) bool {
	ts := LineTime(index)

	return index+1 > w.afterID && !ts.Before(w.since) && (!w.hasUntil || ts.Before(w.until))
}

// endless keeps producing lines until the client disconnects or the server stops.
// It honors the limit like a finite stream does.
func (c *call) endless(event string, next, emitted int, window logWindow, flush func()) {
	ticker := time.NewTicker(endlessInterval)
	defer ticker.Stop()

	for {
		if window.hasLimit && emitted >= window.limit {
			return
		}

		select {
		case <-c.r.Context().Done():
			return
		case <-c.s.done:
			return
		case <-ticker.C:
		}

		if window.selects(next) {
			if !c.writeEvent(event, next, "endless line "+strconv.Itoa(next)) {
				return
			}

			emitted++

			flush()
		}

		next++
	}
}

// writeEvent writes one log event; it reports false when the client is gone.
// GUESS: the data object's fields (date, message, service, instanceId,
// deploymentId) are modelled on Clever Cloud's logs, but the OpenAPI file leaves
// the event body undescribed.
func (c *call) writeEvent(event string, index int, message string) bool {
	data, err := json.Marshal(map[string]any{
		"date":         LineTime(index).Format(time.RFC3339),
		keyMessage:     message,
		"service":      "app",
		"instanceId":   "instance_1",
		"deploymentId": "deployment_1",
	})
	if err != nil {
		return false
	}

	_, err = fmt.Fprintf(c.w, "id: %d\nevent: %s\ndata: %s\n\n", index+1, event, data)

	return err == nil
}

// logLines finds the stored lines of the resource the request names: an
// application for the application route, an application or an add-on (public or
// real id) for the resource route. A resource of another organisation or user is
// not found.
func (c *call) logLines() ([]string, bool) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()

	o := c.s.org(c.userID, c.params[c.op.OrgParam])
	if o == nil {
		return nil, false
	}

	id := c.params[c.op.ResourceParam]

	if a := o.app(id); a != nil {
		return append([]string(nil), a.Logs...), true
	}

	if c.op.Name == "resource_logs" {
		if a := o.addon(id); a != nil {
			return append([]string(nil), a.Logs...), true
		}
	}

	return nil, false
}
