package clevertest

import "time"

// Option configures a Server.
type Option func(*config)

type config struct {
	endlessLogs   bool
	foreignSeries bool
	authorizeUser string
	status        map[string]int
	retryAfter    map[string]int
	delay         map[string]time.Duration
}

func newConfig(opts []Option) config {
	c := config{
		status:     map[string]int{},
		retryAfter: map[string]int{},
		delay:      map[string]time.Duration{},
	}

	for _, o := range opts {
		o(&c)
	}

	return c
}

// WithEndlessLogs makes every log stream keep producing lines until the client
// disconnects, instead of ending with END_OF_STREAM.
func WithEndlessLogs() Option { return func(c *config) { c.endlessLogs = true } }

// WithForeignSeries makes every metrics answer carry one more series, for an
// application that is not in the query's selectors (ForeignAppID), so a caller
// that must filter the answer has something to filter.
func WithForeignSeries() Option { return func(c *config) { c.foreignSeries = true } }

// WithAuthorizeUser sets the user the authorize step approves as (the default is
// the first user added).
func WithAuthorizeUser(id string) Option { return func(c *config) { c.authorizeUser = id } }

// WithStatus makes every request whose path equals path answer code with a JSON
// error body, before any authentication check.
func WithStatus(path string, code int) Option {
	return func(c *config) { c.status[path] = code }
}

// WithRetryAfter adds a Retry-After header, in seconds, to the answers
// WithStatus produces for path (for 429 tests).
func WithRetryAfter(path string, seconds int) Option {
	return func(c *config) { c.retryAfter[path] = seconds }
}

// WithDelay makes the fake wait d before answering requests whose path equals
// path (for timeout tests). The wait ends early when the client gives up.
func WithDelay(path string, d time.Duration) Option {
	return func(c *config) { c.delay[path] = d }
}
