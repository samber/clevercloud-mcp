package dbquery

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// closeTimeout bounds the goodbye to the server when a call ends.
const closeTimeout = 2 * time.Second

// PostgreSQL type OIDs the result shaping treats specially; every other type is
// returned as the text PostgreSQL prints.
const (
	oidBool    = 16
	oidBytea   = 17
	oidInt8    = 20
	oidInt2    = 21
	oidInt4    = 23
	oidOID     = 26
	oidJSON    = 114
	oidFloat4  = 700
	oidFloat8  = 701
	oidNumeric = 1700
	oidJSONB   = 3802
)

// pgTypeNames names the common types; others are "oid<N>".
var pgTypeNames = map[uint32]string{
	oidBool: "bool", oidBytea: "bytea", oidInt8: "int8", oidInt2: "int2", oidInt4: "int4", oidOID: "oid",
	oidJSON: "json", oidFloat4: "float4", oidFloat8: "float8", oidNumeric: "numeric", oidJSONB: "jsonb",
	18: "char", 19: "name", 25: "text", 1042: "bpchar", 1043: "varchar", 1082: "date", 1083: "time",
	1114: "timestamp", 1184: "timestamptz", 1186: "interval", 2950: "uuid", 869: "inet", 650: "cidr",
	1000: "bool[]", 1007: "int4[]", 1016: "int8[]", 1009: "text[]", 1015: "varchar[]", 3807: "jsonb[]",
}

// pgConfig builds the connection settings. The environment variables libpq reads
// (PGHOST, PGSSLMODE...) are overridden by the explicit values; the password is set
// after parsing so it never goes through a URL.
func pgConfig(req Request) (*pgx.ConnConfig, error) {
	c := req.Conn

	sslmode := "prefer"
	if req.Limits.RequireTLS {
		sslmode = "verify-full"

		if req.AcceptSelfSigned {
			// Encrypted, certificate not verified: the connection's opt-in for the
			// self-signed certificates of the Clever Cloud add-on hosts. "require"
			// never falls back to plain text.
			sslmode = "require"
		}
	}

	u := url.URL{
		Scheme: "postgres", User: url.User(c.User), Host: net.JoinHostPort(c.Host, c.Port),
		Path: "/" + c.Database, RawQuery: url.Values{"sslmode": {sslmode}, "application_name": {"clevercloud-mcp"}}.Encode(),
	}

	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, &Error{Kind: KindInvalid, Message: "the add-on's connection settings are not usable", Cause: err}
	}

	cfg.Password = c.Password
	cfg.ConnectTimeout = req.Limits.ConnectTimeout
	// Unnamed statements, text results: nothing is prepared on the connection, so a
	// pooling proxy in front of the database cannot lose one, and every value
	// comes back as the text PostgreSQL prints.
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec

	return cfg, nil
}

func runPostgres(ctx context.Context, req Request) (res Result, err error) {
	cfg, err := pgConfig(req)
	if err != nil {
		return Result{}, err
	}

	// The guard bounds the connection attempt, the TLS negotiation included.
	guard := newConnectGuard(ctx, req.Limits)
	defer guard.close()

	cfg.ConnectTimeout, cfg.DialFunc = 0, guard.dial

	if cfg.TLSConfig != nil {
		cfg.TLSConfig.VerifyConnection = guard.tlsUp
	}

	conn, err := pgx.ConnectConfig(guard.ctx, cfg)
	if err != nil {
		return Result{}, guard.fail(err)
	}

	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()

		// The result is already read; a failed goodbye changes nothing for the caller.
		_ = conn.Close(closeCtx)
	}()

	if err := pgSetup(ctx, conn, req); err != nil {
		return Result{}, err
	}

	queryCtx, cancelQuery := context.WithCancel(ctx)
	defer cancelQuery()

	rows, err := conn.Query(queryCtx, req.Query, req.Params...)
	if err != nil {
		return Result{}, err //nolint:wrapcheck // classify maps it.
	}

	fields := rows.FieldDescriptions()
	cols := pgColumns(fields)
	b := newBuilder(req)
	stopped := false

	for rows.Next() {
		row, size := pgRow(b, fields, rows.RawValues())
		if !b.add(row, size) {
			stopped = true

			break
		}
	}

	if stopped {
		// Drop the connection instead of reading the rest of a result nobody wants.
		cancelQuery()
	}

	rows.Close()

	if err := rows.Err(); err != nil && !stopped {
		return Result{}, err //nolint:wrapcheck // classify maps it.
	}

	res = Result{Columns: cols, Rows: b.rows, Truncated: b.truncated, TruncatedBy: b.truncatedBy, Notices: b.notices()}

	if !stopped {
		pgSetTag(&res, rows.CommandTag())
	}

	return res, nil
}

func pgColumns(fields []pgconn.FieldDescription) []Column {
	cols := make([]Column, len(fields))

	for i, f := range fields {
		cols[i] = Column{Name: f.Name, Type: pgTypeName(f.DataTypeOID)}
	}

	return cols
}

// pgSetTag records the command name and, for a statement that counts rows, the
// number of rows it changed.
func pgSetTag(res *Result, tag pgconn.CommandTag) {
	text := tag.String()
	if text == "" {
		return
	}

	res.Command = pgCommandName(text)

	if tag.Insert() || tag.Update() || tag.Delete() || strings.HasPrefix(text, "MERGE") || strings.HasPrefix(text, "COPY") {
		n := tag.RowsAffected()
		res.RowsAffected = &n
	}
}

// pgSetup runs the session settings. Read mode opens a READ ONLY transaction that
// is never committed: the connection is dropped at the end of the call.
func pgSetup(ctx context.Context, conn *pgx.Conn, req Request) error {
	ms := req.Limits.Timeout.Milliseconds()

	var setup string

	if req.Mode == ModeRead {
		setup = fmt.Sprintf("BEGIN READ ONLY; SET LOCAL statement_timeout = %d; SET LOCAL TIME ZONE 'UTC'", ms)
	} else {
		setup = fmt.Sprintf("SET statement_timeout = %d; SET TIME ZONE 'UTC'", ms)
	}

	// The multi-statement form is ours and carries no caller text.
	if _, err := conn.PgConn().Exec(ctx, setup).ReadAll(); err != nil {
		return err //nolint:wrapcheck // classify maps it.
	}

	return nil
}

func pgTypeName(oid uint32) string {
	if n, ok := pgTypeNames[oid]; ok {
		return n
	}

	return fmt.Sprintf("oid%d", oid)
}

// pgRow shapes the text PostgreSQL sent for one row.
func pgRow(b *builder, fields []pgconn.FieldDescription, raw [][]byte) (row []any, size int) {
	row = make([]any, len(fields))

	for i, f := range fields {
		if raw[i] == nil {
			continue
		}

		cell, n := pgCell(b, f, raw[i])
		row[i] = cell
		size += n
	}

	return row, size
}

func pgCell(b *builder, f pgconn.FieldDescription, raw []byte) (any, int) {
	// A binary column is not expected (results are asked as text); keep it readable anyway.
	if f.Format != 0 {
		return b.binary(raw)
	}

	s := string(raw)

	switch f.DataTypeOID {
	case oidBool:
		return s == "t", len(s)
	case oidInt2, oidInt4, oidInt8, oidOID:
		return integer(s, false), len(s)
	case oidFloat4, oidFloat8:
		return float(s), len(s)
	case oidJSON, oidJSONB:
		return b.jsonValue(s)
	case oidBytea:
		if hexed, ok := strings.CutPrefix(s, `\x`); ok {
			if decoded, err := hex.DecodeString(hexed); err == nil {
				return b.binary(decoded)
			}
		}

		return b.text(s)
	default:
		return b.text(s)
	}
}

// pgCommandName is a command tag without its counts: "INSERT 0 1" is "INSERT",
// "CREATE TABLE" stays.
func pgCommandName(tag string) string {
	words := strings.Fields(tag)

	end := len(words)
	for end > 0 {
		if _, err := strconv.Atoi(words[end-1]); err != nil {
			break
		}

		end--
	}

	return strings.Join(words[:end], " ")
}
