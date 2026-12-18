package dbquery

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// envPostgresAddr names a PostgreSQL server for the integration tests, as host:port.
const envPostgresAddr = "DBQUERY_TEST_PG_ADDR"

const pgFixture = `
CREATE TABLE t(id int primary key, name text, big bigint, price numeric(10,2), at timestamptz, j jsonb, b bytea);
INSERT INTO t VALUES (1,'ada',9007199254740993,12.50,'2026-01-02 03:04:05+00','{"a":1}','\xdeadbeef'),(2,NULL,2,0.1,NULL,NULL,NULL);
CREATE TABLE w(id int primary key, name text);
GRANT SELECT ON t, w TO ro_u;`

var pgServer = integrationServer{addrVar: envPostgresAddr, engine: grants.EnginePostgreSQL, fixture: pgFixture}

func pgRequest(t *testing.T, mode Mode, user, password, query string, params ...any) Request {
	t.Helper()

	return integrationRequest(t, pgServer, mode, user, password, query, params...)
}

func TestPostgresShapes(t *testing.T) {
	t.Parallel()

	req := pgRequest(t, ModeRead, "ro_u", "ropw", "SELECT id, name, big, price, at, j, b FROM t ORDER BY id")

	res, err := Default{}.Run(context.Background(), req)
	require.NoError(t, err)

	require.Equal(t, 2, res.RowCount)
	require.Len(t, res.Columns, 7)
	assert.False(t, res.Truncated)

	row := res.Rows[0]
	assert.EqualValues(t, 1, row[0])
	assert.Equal(t, "9007199254740993", row[2], "a bigint beyond 2^53 must be a string")
	assert.Equal(t, "12.50", row[3], "numeric keeps its scale as a string")
	assert.Equal(t, "2026-01-02 03:04:05+00", row[4])
	assert.Equal(t, map[string]any{"a": json.Number("1")}, row[5])
	assert.Equal(t, map[string]any{"base64": "3q2+7w==", "bytes": 4}, row[6])
	assert.Nil(t, res.Rows[1][1], "NULL is nil")
}

func TestPostgresParams(t *testing.T) {
	t.Parallel()

	req := pgRequest(t, ModeRead, "ro_u", "ropw", "SELECT name FROM t WHERE id = $1", 1)

	res, err := Default{}.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Rows) != 1 || res.Rows[0][0] != "ada" {
		t.Fatalf("rows = %v", res.Rows)
	}
}

func TestPostgresRowLimit(t *testing.T) {
	t.Parallel()

	req := pgRequest(t, ModeRead, "ro_u", "ropw", "SELECT generate_series(1, 50) AS n")
	req.Rows = 10

	res, err := Default{}.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Rows) != 10 || !res.Truncated || res.TruncatedBy != "rows" {
		t.Fatalf("result = %+v", res)
	}
}

func TestPostgresCellCut(t *testing.T) {
	t.Parallel()

	req := pgRequest(t, ModeRead, "ro_u", "ropw", "SELECT repeat('x', 10000) AS s")

	res, err := Default{}.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	s, _ := res.Rows[0][0].(string)
	if len(s) >= 10000 || !strings.Contains(s, "[cut ") || len(res.Notices) == 0 {
		t.Fatalf("cell = %d bytes, notices = %v", len(s), res.Notices)
	}
}

func TestPostgresReadModeCannotWrite(t *testing.T) {
	t.Parallel()

	// Owner credentials on purpose: the READ ONLY transaction alone must stop it.
	req := pgRequest(t, ModeRead, "owner_u", "ownerpw", "INSERT INTO w(id) VALUES (99)")

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindEngine || e.Code != "25006" {
		t.Fatalf("err = %v, want SQLSTATE 25006 (read-only transaction)", err)
	}
}

func TestPostgresReadModeCannotEscapeTheTransaction(t *testing.T) {
	t.Parallel()

	// COMMIT as a second statement is refused by the one-statement rule.
	req := pgRequest(t, ModeRead, "owner_u", "ownerpw", "COMMIT; INSERT INTO w(id) VALUES (98)")

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindInvalid {
		t.Fatalf("err = %v, want an invalid *Error", err)
	}
}

func TestPostgresReadOnlyUserCannotWrite(t *testing.T) {
	t.Parallel()

	req := pgRequest(t, ModeWrite, "ro_u", "ropw", "INSERT INTO w(id) VALUES (97)")

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindEngine || e.Code != "42501" {
		t.Fatalf("err = %v, want SQLSTATE 42501 (permission denied)", err)
	}
}

func TestPostgresWriteMode(t *testing.T) {
	t.Parallel()

	// A failed earlier run may have left the row.
	clean := pgRequest(t, ModeWrite, "owner_u", "ownerpw", "DELETE FROM w WHERE id = 100")
	if _, err := (Default{}).Run(context.Background(), clean); err != nil {
		t.Fatal(err)
	}

	req := pgRequest(t, ModeWrite, "owner_u", "ownerpw", "INSERT INTO w(id, name) VALUES (100, 'tmp')")

	res, err := Default{}.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	if res.RowsAffected == nil || *res.RowsAffected != 1 || res.Command != "INSERT" {
		t.Fatalf("result = %+v", res)
	}

	del := pgRequest(t, ModeWrite, "owner_u", "ownerpw", "DELETE FROM w WHERE id = 100")
	if _, err := (Default{}).Run(context.Background(), del); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresTimeout(t *testing.T) {
	t.Parallel()

	req := pgRequest(t, ModeRead, "ro_u", "ropw", "SELECT pg_sleep(5)")
	req.Limits.Timeout = 500 * 1e6 // 500 ms

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || (e.Kind != KindTimeout && (e.Kind != KindEngine || e.Code != "57014")) {
		t.Fatalf("err = %v, want a timeout", err)
	}
}

func TestPostgresAuthFailureIsGeneric(t *testing.T) {
	t.Parallel()

	req := pgRequest(t, ModeRead, "ro_u", "not-the-password", "SELECT 1")

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindAuth {
		t.Fatalf("err = %v, want an auth *Error", err)
	}

	if strings.Contains(e.Message, "ro_u") || strings.Contains(e.Message, "not-the-password") {
		t.Fatalf("message leaks: %q", e.Message)
	}
}

func TestPostgresSyntaxError(t *testing.T) {
	t.Parallel()

	req := pgRequest(t, ModeRead, "ro_u", "ropw", "SELEC 1")

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindEngine || e.Code != "42601" {
		t.Fatalf("err = %v", err)
	}
}
