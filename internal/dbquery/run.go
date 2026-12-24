package dbquery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Default is the production Runner: it connects to the real databases.
type Default struct{}

// Run checks req, runs it on the engine it names and shapes the answer. The
// connection is closed before it returns, whatever the outcome.
func (Default) Run(ctx context.Context, req Request) (Result, error) {
	if err := checkRequest(req); err != nil {
		return Result{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, req.Limits.Timeout)
	defer cancel()

	start := time.Now()

	var (
		res Result
		err error
	)

	switch req.Engine {
	case grants.EnginePostgreSQL:
		res, err = runPostgres(ctx, req)
	case grants.EngineMySQL:
		res, err = runMySQL(ctx, req)
	case grants.EngineRedis:
		res, err = runRedis(ctx, req)
	default:
		return Result{}, invalid("unknown database engine")
	}

	if err != nil {
		return Result{}, classify(ctx, err)
	}

	res.Engine, res.Mode = string(req.Engine), string(req.Mode)
	res.DurationMS = time.Since(start).Milliseconds()
	res.RowCount = len(res.Rows)

	if res.Columns == nil {
		res.Columns = []Column{}
	}

	if res.Notices == nil {
		res.Notices = []string{}
	}

	res.Notices = append(relaxNotices(req), res.Notices...)
	res.Summary = summary(res)

	return res, nil
}

// Validate checks what can be checked without a connection: the mode and the
// statement or command, with the engine's guard. Callers run it before they
// fetch any credential. It reads only the Engine, Mode, Query, Params and Args of
// the request.
func Validate(req Request) error {
	if !req.Mode.Valid() {
		return invalid("mode must be \"read\" or \"write\"")
	}

	switch req.Engine {
	case grants.EnginePostgreSQL, grants.EngineMySQL:
		if req.AllowPlaintext {
			return invalid(msgPlaintextRedisOnly)
		}

		return checkSQLRequest(req)
	case grants.EngineRedis:
		if req.AcceptSelfSigned {
			return invalid(msgSelfSignedSQLOnly)
		}

		_, err := checkRedis(req.Args, req.Mode)

		return err
	default:
		return invalid("unknown database engine")
	}
}

// checkRequest refuses a call before any connection: the limits, the settings and
// what Validate checks.
func checkRequest(req Request) error {
	lim := req.Limits
	if lim.MaxRows <= 0 || lim.MaxBytes <= 0 || lim.MaxCellBytes <= 0 || lim.Timeout <= 0 || lim.ConnectTimeout <= 0 {
		return errors.New("dbquery: limits are not set")
	}

	if req.Conn.Host == "" || req.Conn.Port == "" {
		return invalid("the add-on's connection settings are incomplete")
	}

	if req.AcceptSelfSigned && !selfSignedHostAllowed(req.Conn.Host) {
		return invalid(msgSelfSignedHost)
	}

	if req.AllowPlaintext && !selfSignedHostAllowed(req.Conn.Host) {
		return invalid(msgPlaintextHost)
	}

	return Validate(req)
}

// checkSQLRequest is the check of a PostgreSQL or MySQL statement.
func checkSQLRequest(req Request) error {
	if len(req.Params) > maxParams {
		return invalid("a statement takes at most %d parameters", maxParams)
	}

	if err := checkSQLText(req.Query); err != nil {
		return err
	}

	if req.Engine == grants.EngineMySQL && req.Mode == ModeRead {
		return checkMySQLRead(req.Query)
	}

	return nil
}

// summary is the one line that says what ran and what came back.
func summary(r Result) string {
	var s string

	switch {
	case r.RowsAffected != nil:
		s = fmt.Sprintf("%d %s affected", *r.RowsAffected, plural(int(*r.RowsAffected), "row"))
	default:
		s = fmt.Sprintf("%d %s", r.RowCount, plural(r.RowCount, "row"))
	}

	if r.Truncated {
		s += " (truncated by " + r.TruncatedBy + ")"
	}

	return s + " in " + strconv.FormatInt(r.DurationMS, 10) + " ms"
}

// plural adds an s unless n is 1.
func plural(n int, word string) string {
	if n == 1 {
		return word
	}

	return word + "s"
}
