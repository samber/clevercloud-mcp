package dbquery

import (
	"context"
	"crypto/tls"
	"database/sql"
	"net"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// mysqlTLSPreferred is the driver's name for encryption without verification,
// falling back to plain text when the server has none.
const mysqlTLSPreferred = "preferred"

// mysqlConfig builds the connection settings.
func mysqlConfig(req Request, guard *connectGuard) *mysql.Config {
	c := req.Conn
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd = c.User, c.Password
	cfg.Net, cfg.Addr, cfg.DBName = "tcp", net.JoinHostPort(c.Host, c.Port), c.Database
	cfg.Timeout, cfg.DialFunc = req.Limits.ConnectTimeout, guard.dial
	cfg.ReadTimeout, cfg.WriteTimeout = req.Limits.Timeout, req.Limits.Timeout
	cfg.Loc = time.UTC
	// Times come back as the text MySQL prints, in UTC.
	cfg.ParseTime = false
	cfg.Params = map[string]string{"time_zone": "'+00:00'"}
	// One statement per call, no file loading, no old or clear-text login.
	cfg.MultiStatements = false
	cfg.AllowAllFiles = false
	cfg.AllowCleartextPasswords = false
	cfg.AllowOldPasswords = false

	if req.Limits.RequireTLS {
		cfg.TLS = &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12, VerifyConnection: guard.tlsUp}
		// Encrypted, certificate not verified: the connection's opt-in for the
		// self-signed certificates of the Clever Cloud add-on hosts. Never the default.
		cfg.TLS.InsecureSkipVerify = req.AcceptSelfSigned //nolint:gosec,nolintlint // opt-in per connection, Clever Cloud hosts only, approved by the owner; the CI linter flags G402, the local one does not.
	} else {
		cfg.TLSConfig = mysqlTLSPreferred
	}

	return cfg
}

func runMySQL(ctx context.Context, req Request) (res Result, err error) {
	// The guard bounds the connection attempt, the TLS negotiation included.
	guard := newConnectGuard(ctx, req.Limits)
	defer guard.close()

	connector, err := mysql.NewConnector(mysqlConfig(req, guard))
	if err != nil {
		return Result{}, &Error{Kind: KindInvalid, Message: "the add-on's connection settings are not usable", Cause: err}
	}

	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)

	defer func() {
		// The answer is read; a failed close changes nothing for the caller.
		_ = db.Close()
	}()

	conn, err := db.Conn(guard.ctx)
	if err != nil {
		return Result{}, guard.fail(err)
	}

	defer func() { _ = conn.Close() }()

	var q interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	} = conn

	if req.Mode == ModeRead {
		// START TRANSACTION READ ONLY: the engine refuses every write, whatever the statement.
		tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return Result{}, err //nolint:wrapcheck // classify maps it.
		}

		// Never committed: closing the connection ends it.
		defer func() { _ = tx.Rollback() }()

		q = tx
	}

	if req.Mode == ModeWrite && !returnsRows(req.Query) {
		out, err := q.ExecContext(ctx, req.Query, req.Params...)
		if err != nil {
			return Result{}, err //nolint:wrapcheck // classify maps it.
		}

		n, err := out.RowsAffected()
		if err != nil {
			return Result{Columns: []Column{}, Rows: [][]any{}}, nil
		}

		return Result{Columns: []Column{}, Rows: [][]any{}, RowsAffected: &n, Command: firstWord(req.Query)}, nil
	}

	queryCtx, cancelQuery := context.WithCancel(ctx)
	defer cancelQuery()

	rows, err := q.QueryContext(queryCtx, req.Query, req.Params...)
	if err != nil {
		return Result{}, err //nolint:wrapcheck // classify maps it.
	}

	return mysqlRows(rows, cancelQuery, req)
}

// mysqlRows shapes the rows of a query. It closes rows.
func mysqlRows(rows *sql.Rows, cancelQuery context.CancelFunc, req Request) (Result, error) {
	types, err := rows.ColumnTypes()
	if err != nil {
		_ = rows.Close()

		return Result{}, err //nolint:wrapcheck // classify maps it.
	}

	cols := make([]Column, len(types))
	for i, t := range types {
		cols[i] = Column{Name: t.Name(), Type: strings.ToLower(t.DatabaseTypeName())}
	}

	b := newBuilder(req)
	raw := make([]sql.RawBytes, len(types))
	dest := make([]any, len(types))

	for i := range raw {
		dest[i] = &raw[i]
	}

	stopped := false

	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			_ = rows.Close()

			return Result{}, err //nolint:wrapcheck // classify maps it.
		}

		row, size := mysqlRow(b, types, raw)
		if !b.add(row, size) {
			stopped = true

			break
		}
	}

	if stopped {
		// Drop the connection instead of reading the rest of a result nobody wants.
		cancelQuery()
	}

	_ = rows.Close()

	if err := rows.Err(); err != nil && !stopped {
		return Result{}, err //nolint:wrapcheck // classify maps it.
	}

	return Result{Columns: cols, Rows: b.rows, Truncated: b.truncated, TruncatedBy: b.truncatedBy, Notices: b.notices()}, nil
}

func mysqlRow(b *builder, types []*sql.ColumnType, raw []sql.RawBytes) (row []any, size int) {
	row = make([]any, len(types))

	for i, t := range types {
		if raw[i] == nil {
			continue
		}

		cell, n := mysqlCell(b, strings.ToUpper(t.DatabaseTypeName()), raw[i])
		row[i] = cell
		size += n
	}

	return row, size
}

func mysqlCell(b *builder, typ string, raw []byte) (any, int) {
	s := string(raw)

	switch typ {
	case "TINYINT", "SMALLINT", "MEDIUMINT", "INT", "BIGINT", "YEAR":
		return integer(s, false), len(s)
	case "UNSIGNED TINYINT", "UNSIGNED SMALLINT", "UNSIGNED MEDIUMINT", "UNSIGNED INT", "UNSIGNED BIGINT":
		return integer(s, true), len(s)
	case "FLOAT", "DOUBLE":
		return float(s), len(s)
	case "JSON":
		return b.jsonValue(s)
	case "BLOB", "BINARY", "VARBINARY", "BIT", "GEOMETRY", "TINYBLOB", "MEDIUMBLOB", "LONGBLOB":
		return b.binary(raw)
	default:
		return b.text(s)
	}
}

// firstWord is the statement's first keyword, for the completion tag.
func firstWord(q string) string {
	words, _ := sqlTokens(q)
	if len(words) == 0 {
		return ""
	}

	return words[0]
}
