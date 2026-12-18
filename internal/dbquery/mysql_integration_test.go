package dbquery

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// envMySQLAddr names a MySQL or MariaDB server for the integration tests, as host:port.
const envMySQLAddr = "DBQUERY_TEST_MYSQL_ADDR"

const mysqlFixture = `
CREATE TABLE t(id int primary key, name text, big bigint, price decimal(10,2), at datetime, j json, b blob);
INSERT INTO t VALUES (1,'ada',9007199254740993,12.50,'2026-01-02 03:04:05','{"a":1}',x'deadbeef'),(2,NULL,2,0.1,NULL,NULL,NULL);
CREATE TABLE w(id int primary key, name text);`

var mysqlServer = integrationServer{addrVar: envMySQLAddr, engine: grants.EngineMySQL, fixture: mysqlFixture}

func myRequest(t *testing.T, mode Mode, user, password, query string, params ...any) Request {
	t.Helper()

	return integrationRequest(t, mysqlServer, mode, user, password, query, params...)
}

func TestMySQLShapes(t *testing.T) {
	t.Parallel()

	res, err := Default{}.Run(context.Background(), myRequest(t, ModeRead, "ro_u", "ropw", "SELECT id, name, big, price, at, j, b FROM t WHERE id <= 2 ORDER BY id"))
	if err != nil {
		t.Fatal(err)
	}

	if res.RowCount != 2 || len(res.Columns) != 7 {
		t.Fatalf("result = %+v", res)
	}

	row := res.Rows[0]
	if row[2] != "9007199254740993" {
		t.Errorf("a bigint beyond 2^53 must be a string, got %#v", row[2])
	}

	if row[3] != "12.50" {
		t.Errorf("decimal = %#v", row[3])
	}

	if m, ok := row[6].(map[string]any); !ok || m["base64"] != "3q2+7w==" {
		t.Errorf("blob = %#v", row[6])
	}

	if res.Rows[1][1] != nil {
		t.Errorf("NULL must be nil, got %#v", res.Rows[1][1])
	}
}

func TestMySQLParams(t *testing.T) {
	t.Parallel()

	res, err := Default{}.Run(context.Background(), myRequest(t, ModeRead, "ro_u", "ropw", "SELECT name FROM t WHERE id = ?", 1))
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Rows) != 1 || res.Rows[0][0] != "ada" {
		t.Fatalf("rows = %v", res.Rows)
	}
}

func TestMySQLReadGuard(t *testing.T) {
	t.Parallel()

	// The keyword guard answers before any connection.
	req := myRequest(t, ModeRead, "ro_u", "ropw", "DELETE FROM w")
	req.Conn.Port = "1"

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindInvalid {
		t.Fatalf("err = %v, want an invalid *Error", err)
	}
}

func TestMySQLReadModeTransactionIsReadOnly(t *testing.T) {
	t.Parallel()

	// A SELECT that writes through a function would still be stopped by READ ONLY;
	// here the owner runs a statement the keyword guard lets through (WITH) that
	// the read-only transaction refuses.
	req := myRequest(t, ModeRead, "owner_u", "ownerpw", "WITH x AS (SELECT 1) INSERT INTO w(id) SELECT 7 FROM x")

	_, err := Default{}.Run(context.Background(), req)
	if err == nil {
		t.Fatal("an INSERT must not run in read mode")
	}
}

func TestMySQLWriteMode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	for _, q := range []string{"DELETE FROM w WHERE id = 100"} {
		if _, err := (Default{}).Run(ctx, myRequest(t, ModeWrite, "owner_u", "ownerpw", q)); err != nil {
			t.Fatal(err)
		}
	}

	res, err := Default{}.Run(ctx, myRequest(t, ModeWrite, "owner_u", "ownerpw", "INSERT INTO w(id, name) VALUES (100, 'tmp')"))
	if err != nil {
		t.Fatal(err)
	}

	if res.RowsAffected == nil || *res.RowsAffected != 1 || res.Command != "INSERT" {
		t.Fatalf("result = %+v", res)
	}

	if _, err := (Default{}).Run(ctx, myRequest(t, ModeWrite, "owner_u", "ownerpw", "DELETE FROM w WHERE id = 100")); err != nil {
		t.Fatal(err)
	}
}

func TestMySQLReadOnlyUserCannotWrite(t *testing.T) {
	t.Parallel()

	_, err := Default{}.Run(context.Background(), myRequest(t, ModeWrite, "ro_u", "ropw", "INSERT INTO w(id) VALUES (97)"))

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindEngine {
		t.Fatalf("err = %v, want an engine error", err)
	}
}

func TestMySQLOneStatement(t *testing.T) {
	t.Parallel()

	_, err := Default{}.Run(context.Background(), myRequest(t, ModeWrite, "owner_u", "ownerpw", "SELECT 1; DROP TABLE w"))

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindInvalid {
		t.Fatalf("err = %v, want an invalid *Error", err)
	}
}

func TestMySQLAuthFailureIsGeneric(t *testing.T) {
	t.Parallel()

	_, err := Default{}.Run(context.Background(), myRequest(t, ModeRead, "ro_u", "bad-password", "SELECT 1"))

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindAuth {
		t.Fatalf("err = %v, want an auth *Error", err)
	}

	if strings.Contains(e.Message, "ro_u") || strings.Contains(e.Message, "127.0.0.1") {
		t.Fatalf("message leaks: %q", e.Message)
	}
}

func TestMySQLTimeout(t *testing.T) {
	t.Parallel()

	req := myRequest(t, ModeRead, "ro_u", "ropw", "SELECT SLEEP(5)")
	req.Limits.Timeout = 500 * 1e6

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindTimeout {
		t.Fatalf("err = %v, want a timeout", err)
	}
}

func TestMySQLRowLimit(t *testing.T) {
	t.Parallel()

	req := myRequest(t, ModeRead, "ro_u", "ropw", "SELECT seq FROM seq_1_to_50")
	req.Rows = 10

	res, err := Default{}.Run(context.Background(), req)
	if err != nil {
		t.Skipf("no sequence engine here: %v", err)
	}

	if len(res.Rows) != 10 || !res.Truncated {
		t.Fatalf("result = %+v", res)
	}
}
