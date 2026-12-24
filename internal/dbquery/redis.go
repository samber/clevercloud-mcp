package dbquery

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
)

// Column names of the Redis shapes.
const (
	colValue  = "value"
	colKey    = "key"
	colMember = "member"
	colScore  = "score"
)

func redisOptions(req Request) *redis.Options {
	c := req.Conn

	opts := &redis.Options{
		Addr:         net.JoinHostPort(c.Host, c.Port),
		Password:     c.Password,
		DB:           c.DB,
		Protocol:     2,
		DialTimeout:  req.Limits.ConnectTimeout,
		ReadTimeout:  req.Limits.Timeout,
		WriteTimeout: req.Limits.Timeout,
		// One connection, no retry: a command that was sent is never sent twice.
		PoolSize:   1,
		MaxRetries: -1,
		// The client library would send CLIENT SETINFO, a command this server refuses to run.
		DisableIdentity: true,
	}

	if req.Limits.RequireTLS && !plaintextRedis(req) {
		opts.TLSConfig = &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}
		// Our own dialer ends a silent server at the handshake bound; one attempt:
		// the client's default of 5 would hold the call for five bounds.
		opts.Dialer = redisDialer(opts.TLSConfig, req.Limits)
		opts.DialerRetries = 1
		// The client's per-attempt bound must not end the attempt before ours: the
		// TCP connection has ConnectTimeout, the negotiation its own bound after it.
		opts.DialTimeout = req.Limits.ConnectTimeout + handshakeTimeout(req.Limits)
	}

	return opts
}

func runRedis(ctx context.Context, req Request) (Result, error) {
	name, err := checkRedis(req.Args, req.Mode)
	if err != nil {
		return Result{}, err
	}

	client := redis.NewClient(redisOptions(req))

	defer func() {
		// The answer is read; a failed close changes nothing for the caller.
		_ = client.Close()
	}()

	args := make([]any, len(req.Args))
	for i, a := range req.Args {
		args[i] = a
	}

	val, err := client.Do(ctx, args...).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return Result{}, err //nolint:wrapcheck // classify maps it.
	}

	if errors.Is(err, redis.Nil) {
		val = nil
	}

	b := newBuilder(req)
	res := shapeRedis(b, name, val)
	res.Command = strings.ToUpper(req.Args[0])

	return res, nil
}

// shapeRedis turns a Redis reply into the generic result: a scalar is one row, an
// array one row per element, a hash (HGETALL) one row per field. A cursor command
// (SCAN and its kin) answers its cursor apart from its rows.
func shapeRedis(b *builder, name string, val any) Result {
	switch name {
	case cmdScan, cmdSScan, cmdHScan, cmdZScan:
		return shapeScan(b, name, val)
	case cmdHGetAll:
		if list, ok := val.([]any); ok {
			return pairs(b, []Column{{Name: colKey}, {Name: colValue}}, list)
		}
	}

	list, ok := val.([]any)
	if !ok {
		row, size := redisRow(b, val)
		b.add([]any{row}, size)

		return redisResult(b, []Column{{Name: colValue}})
	}

	for _, item := range list {
		row, size := redisRow(b, item)
		if !b.add([]any{row}, size) {
			break
		}
	}

	return redisResult(b, []Column{{Name: colValue}})
}

// shapeScan reads the [cursor, items] reply of a cursor command.
func shapeScan(b *builder, name string, val any) Result {
	reply, _ := val.([]any)
	if len(reply) != 2 {
		return redisResult(b, []Column{{Name: colValue}})
	}

	cursor, _ := reply[0].(string)
	items, _ := reply[1].([]any)

	var res Result

	switch name {
	case cmdHScan:
		res = pairs(b, []Column{{Name: colKey}, {Name: colValue}}, items)
	case cmdZScan:
		res = pairs(b, []Column{{Name: colMember}, {Name: colScore}}, items)
	default:
		column := colKey
		if name == cmdSScan {
			column = colMember
		}

		for _, item := range items {
			row, size := redisRow(b, item)
			if !b.add([]any{row}, size) {
				break
			}
		}

		res = redisResult(b, []Column{{Name: column}})
	}

	if cursor != "" && cursor != "0" {
		res.NextCursor = cursor
	}

	return res
}

// pairs shapes a flat [k1, v1, k2, v2...] reply into two columns.
func pairs(b *builder, cols []Column, list []any) Result {
	for i := 0; i+1 < len(list); i += 2 {
		k, ks := redisRow(b, list[i])
		v, vs := redisRow(b, list[i+1])

		if !b.add([]any{k, v}, ks+vs) {
			break
		}
	}

	return redisResult(b, cols)
}

func redisResult(b *builder, cols []Column) Result {
	return Result{Columns: cols, Rows: b.rows, Truncated: b.truncated, TruncatedBy: b.truncatedBy, Notices: b.notices()}
}

// redisRow shapes one reply value: strings as text (binary-safe), integers as
// numbers, nested arrays and maps as nested JSON.
func redisRow(b *builder, v any) (cell any, size int) {
	switch t := v.(type) {
	case nil:
		return nil, 0
	case string:
		if !utf8.ValidString(t) {
			return b.binary([]byte(t))
		}

		return b.text(t)
	case int64:
		return t, len(strconv.FormatInt(t, 10))
	case float64:
		return t, 8
	case bool:
		return t, 1
	case []any:
		out := make([]any, len(t))

		for i, item := range t {
			c, n := redisRow(b, item)
			out[i] = c
			size += n
		}

		return out, size
	case map[any]any:
		out := make(map[string]any, len(t))

		for k, item := range t {
			c, n := redisRow(b, item)
			ks, _ := k.(string)
			out[ks] = c
			size += n + len(ks)
		}

		return out, size
	default:
		s := strings.TrimSpace(toString(t))

		return b.text(s)
	}
}

func toString(v any) string {
	if s, ok := v.(interface{ String() string }); ok {
		return s.String()
	}

	return ""
}
