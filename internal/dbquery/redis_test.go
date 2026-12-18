package dbquery

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

func redisRequest(t *testing.T, mr *miniredis.Miniredis, mode Mode, args ...string) Request {
	t.Helper()

	host, port, found := strings.Cut(mr.Addr(), ":")
	if !found {
		t.Fatalf("unexpected address %q", mr.Addr())
	}

	lim := DefaultLimits()
	lim.RequireTLS = false

	return Request{
		Engine: grants.EngineRedis,
		Mode:   mode,
		Conn:   Conn{Host: host, Port: port},
		Args:   args,
		Limits: lim,
	}
}

// seededRedis starts a fake Redis server holding one key of each kind the tests read.
func seededRedis(t *testing.T) *miniredis.Miniredis {
	t.Helper()

	mr := miniredis.RunT(t)

	require.NoError(t, mr.Set("greeting", "hello"))
	mr.HSet("user:1", "name", "ada", "role", "admin")
	_, err := mr.RPush("queue", "a", "b", "c")
	require.NoError(t, err)
	_, err = mr.SetAdd("tags", "x")
	require.NoError(t, err)
	_, err = mr.ZAdd("board", 1.5, "p1")
	require.NoError(t, err)

	return mr
}

func runRedisOK(t *testing.T, req Request) Result {
	t.Helper()

	res, err := Default{}.Run(context.Background(), req)
	require.NoError(t, err)

	return res
}

func TestRunRedisScalar(t *testing.T) {
	t.Parallel()

	res := runRedisOK(t, redisRequest(t, seededRedis(t), ModeRead, cmdGet, "greeting"))

	assert.Equal(t, "redis", res.Engine)
	assert.Equal(t, "read", res.Mode)
	assert.Equal(t, cmdGet, res.Command)
	require.Len(t, res.Rows, 1)
	assert.Equal(t, "hello", res.Rows[0][0])
	assert.Equal(t, 1, res.RowCount)
}

func TestRunRedisMissingKeyIsNull(t *testing.T) {
	t.Parallel()

	res := runRedisOK(t, redisRequest(t, seededRedis(t), ModeRead, cmdGet, "nope"))

	require.Len(t, res.Rows, 1)
	assert.Nil(t, res.Rows[0][0])
}

func TestRunRedisHashAsPairs(t *testing.T) {
	t.Parallel()

	res := runRedisOK(t, redisRequest(t, seededRedis(t), ModeRead, cmdHGetAll, "user:1"))

	require.Len(t, res.Columns, 2)
	assert.Equal(t, "key", res.Columns[0].Name)
	assert.Len(t, res.Rows, 2)
}

func TestRunRedisListIsOneRowPerElement(t *testing.T) {
	t.Parallel()

	res := runRedisOK(t, redisRequest(t, seededRedis(t), ModeRead, "LRANGE", "queue", "0", "-1"))

	require.Len(t, res.Rows, 3)
	assert.Equal(t, "c", res.Rows[2][0])
}

func TestRunRedisRowLimitTruncates(t *testing.T) {
	t.Parallel()

	req := redisRequest(t, seededRedis(t), ModeRead, "LRANGE", "queue", "0", "-1")
	req.Rows = 2

	res := runRedisOK(t, req)

	assert.Len(t, res.Rows, 2)
	assert.True(t, res.Truncated)
	assert.Equal(t, "rows", res.TruncatedBy)
}

func TestRunRedisScanColumns(t *testing.T) {
	t.Parallel()

	res := runRedisOK(t, redisRequest(t, seededRedis(t), ModeRead, cmdScan, "0", "COUNT", "2"))

	require.Len(t, res.Columns, 1)
	assert.Equal(t, "key", res.Columns[0].Name)
}

func TestRunRedisReadModeRefusesAWriteBeforeConnecting(t *testing.T) {
	t.Parallel()

	mr := seededRedis(t)
	req := redisRequest(t, mr, ModeRead, "SET", "greeting", "bye")
	req.Conn.Port = "1" // nothing listens: the guard must answer first.

	_, err := Default{}.Run(context.Background(), req)

	e := asError(t, err)
	assert.Equal(t, KindInvalid, e.Kind)

	got, getErr := mr.Get("greeting")
	require.NoError(t, getErr)
	assert.Equal(t, "hello", got)
}

func TestRunRedisWriteModeWrites(t *testing.T) {
	t.Parallel()

	mr := seededRedis(t)
	res := runRedisOK(t, redisRequest(t, mr, ModeWrite, "SET", "written", "1"))

	assert.Equal(t, "write", res.Mode)

	got, err := mr.Get("written")
	require.NoError(t, err)
	assert.Equal(t, "1", got)
}

func TestRunRedisEngineErrorIsShown(t *testing.T) {
	t.Parallel()

	_, err := Default{}.Run(context.Background(), redisRequest(t, seededRedis(t), ModeWrite, "LPUSH", "greeting", "x"))

	e := asError(t, err)
	assert.Equal(t, KindEngine, e.Kind)
	assert.Contains(t, e.Message, "WRONGTYPE")
}

func TestRunRedisAuth(t *testing.T) {
	t.Parallel()

	mr := miniredis.RunT(t)
	mr.RequireAuth("right")

	req := redisRequest(t, mr, ModeRead, cmdGet, "k")
	req.Conn.Password = "wrong"

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindAuth {
		t.Fatalf("err = %v, want an auth *Error", err)
	}

	if strings.Contains(e.Message, "wrong") || strings.Contains(e.Message, "127.0.0.1") {
		t.Fatalf("message leaks: %q", e.Message)
	}
}

func TestRunRedisUnreachableHidesTheAddress(t *testing.T) {
	t.Parallel()

	mr := miniredis.RunT(t)
	req := redisRequest(t, mr, ModeRead, cmdGet, "k")
	addr := mr.Addr()

	mr.Close()

	_, err := Default{}.Run(context.Background(), req)

	var e *Error
	if !errors.As(err, &e) || (e.Kind != KindUnreachable && e.Kind != KindTimeout) {
		t.Fatalf("err = %v", err)
	}

	if strings.Contains(e.Message, addr) || strings.Contains(e.Error(), "127.0.0.1") {
		t.Fatalf("message leaks the address: %q", e.Message)
	}
}

func TestRunRefusesUnsetLimits(t *testing.T) {
	t.Parallel()

	req := Request{Engine: grants.EngineRedis, Mode: ModeRead, Conn: Conn{Host: "h", Port: "1"}, Args: []string{cmdGet, "k"}}

	if _, err := (Default{}).Run(context.Background(), req); err == nil {
		t.Fatal("limits not set must fail")
	}
}
