package dbquery

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckSQLText(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		sql  string
		ok   bool
	}{
		{"plain select", "SELECT 1", true},
		{"trailing semicolon", "SELECT 1;", true},
		{"trailing semicolon and comment", "SELECT 1; -- done", true},
		{"semicolon in a string", "SELECT 'a;b'", true},
		{"semicolon in a quoted identifier", `SELECT "a;b" FROM t`, true},
		{"semicolon in a comment", "SELECT 1 /* ; DROP TABLE t */", true},
		{"two statements", "SELECT 1; DROP TABLE t", false},
		{"two statements after comment", "SELECT 1 -- x\n; DELETE FROM t", false},
		{"empty", "   ", false},
		{"nul byte", "SELECT '\x00'", false},
		{"too long", "SELECT '" + strings.Repeat("a", maxQueryBytes) + "'", false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			err := checkSQLText(c.sql)
			if c.ok != (err == nil) {
				t.Fatalf("checkSQLText(%q) = %v, want ok=%v", c.name, err, c.ok)
			}

			if err != nil {
				var e *Error
				if !errors.As(err, &e) || e.Kind != KindInvalid {
					t.Fatalf("error is %v, want an invalid *Error", err)
				}
			}
		})
	}
}

func TestCheckMySQLRead(t *testing.T) {
	t.Parallel()

	cases := []struct {
		sql string
		ok  bool
	}{
		{"SELECT * FROM t", true},
		{"  select 1", true},
		{"/* c */ SHOW TABLES", true},
		{"DESCRIBE t", true},
		{"EXPLAIN SELECT 1", true},
		{"WITH x AS (SELECT 1) SELECT * FROM x", true},
		{"SELECT 'INTO OUTFILE'", true},
		{"INSERT INTO t VALUES (1)", false},
		{"DELETE FROM t", false},
		{"DROP TABLE t", false},
		{"SET @a = 1", false},
		{"SELECT * FROM t INTO OUTFILE '/tmp/x'", false},
		{"SELECT 1 INTO DUMPFILE '/tmp/x'", false},
		{"SELECT LOAD_FILE('/etc/passwd')", false},
	}

	for _, c := range cases {
		err := checkMySQLRead(c.sql)
		if c.ok != (err == nil) {
			t.Errorf("checkMySQLRead(%q) = %v, want ok=%v", c.sql, err, c.ok)
		}
	}
}

func TestReturnsRows(t *testing.T) {
	t.Parallel()

	for sql, want := range map[string]bool{
		"SELECT 1":          true,
		"show tables":       true,
		"INSERT INTO t":     false,
		"UPDATE t SET a=1":  false,
		"":                  false,
		"-- only a comment": false,
	} {
		if got := returnsRows(sql); got != want {
			t.Errorf("returnsRows(%q) = %v, want %v", sql, got, want)
		}
	}
}

func TestCheckRedis(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		args []string
		mode Mode
		ok   bool
		want string
	}{
		{"get", []string{"get", "k"}, ModeRead, true, cmdGet},
		{"two-word command", []string{"object", "encoding", "k"}, ModeRead, true, "OBJECT ENCODING"},
		{"scan", []string{cmdScan, "0", "COUNT", "100"}, ModeRead, true, cmdScan},
		{"set refused in read", []string{"SET", "k", "v"}, ModeRead, false, ""},
		{"set allowed in write", []string{"SET", "k", "v"}, ModeWrite, true, "SET"},
		{"unknown command refused in read", []string{"NEWCOMMAND", "k"}, ModeRead, false, ""},
		{"unknown object subcommand refused in read", []string{"OBJECT", "HELP"}, ModeRead, false, ""},
		{"eval never", []string{"EVAL", "return 1", "0"}, ModeWrite, false, ""},
		{"flushall never", []string{"FLUSHALL"}, ModeWrite, false, ""},
		{"keys never", []string{"KEYS", "*"}, ModeRead, false, ""},
		{"config never", []string{"CONFIG", cmdGet, "*"}, ModeRead, false, ""},
		{"blocking pop never", []string{"BLPOP", "l", "0"}, ModeWrite, false, ""},
		{"xread block refused", []string{"XREAD", "BLOCK", "0", "STREAMS", "s", "$"}, ModeRead, false, ""},
		{"xread without block", []string{"XREAD", "STREAMS", "s", "0"}, ModeRead, true, "XREAD"},
		{"scan count too large", []string{cmdScan, "0", "COUNT", "100000"}, ModeRead, false, ""},
		{"scan count not a number", []string{cmdScan, "0", "COUNT", "x"}, ModeRead, false, ""},
		{"empty", nil, ModeRead, false, ""},
		{"blank name", []string{" "}, ModeRead, false, ""},
	}

	for _, c := range cases {
		name, err := checkRedis(c.args, c.mode)
		if c.ok != (err == nil) {
			t.Errorf("%s: checkRedis = %v, want ok=%v", c.name, err, c.ok)

			continue
		}

		if c.ok && name != c.want {
			t.Errorf("%s: name = %q, want %q", c.name, name, c.want)
		}
	}
}

func TestRedisAllowlistHasNoNeverCommand(t *testing.T) {
	t.Parallel()

	for k := range redisReadCommands {
		first, _, _ := strings.Cut(k, " ")
		if redisNeverCommands[first] {
			t.Errorf("%s is both a read command and a never command", k)
		}
	}
}
