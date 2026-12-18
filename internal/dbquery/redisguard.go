package dbquery

import (
	"slices"
	"strings"
)

// redisReadCommands is the allowlist of read mode: a command is read-only only
// if it is listed here. Anything unknown is refused, so a command Redis adds later
// is never run by accident. A two-word entry names a command and its subcommand.
var redisReadCommands = map[string]bool{
	// Strings.
	cmdGet: true, "MGET": true, "STRLEN": true, "GETRANGE": true, "SUBSTR": true, "LCS": true,
	// Keys.
	cmdScan: true, "DBSIZE": true, "RANDOMKEY": true, "SORT_RO": true, "BITFIELD_RO": true, "XINFO": true,
	"EXISTS": true, "TYPE": true, "TTL": true, "PTTL": true, "EXPIRETIME": true, "PEXPIRETIME": true,
	// Hashes.
	"HGET": true, "HMGET": true, "HGETALL": true, "HKEYS": true, "HVALS": true, "HLEN": true,
	"HEXISTS": true, "HSTRLEN": true, cmdHScan: true, "HRANDFIELD": true,
	// Lists.
	"LRANGE": true, "LLEN": true, "LINDEX": true, "LPOS": true,
	// Sets.
	"SMEMBERS": true, "SCARD": true, "SISMEMBER": true, "SMISMEMBER": true, "SRANDMEMBER": true,
	cmdSScan: true, "SINTER": true, "SUNION": true, "SDIFF": true, "SINTERCARD": true,
	// Sorted sets.
	"ZRANGE": true, "ZRANGEBYSCORE": true, "ZRANGEBYLEX": true, "ZREVRANGE": true, "ZREVRANGEBYSCORE": true,
	"ZREVRANGEBYLEX": true, "ZSCORE": true, "ZMSCORE": true, "ZCARD": true, "ZCOUNT": true, "ZLEXCOUNT": true,
	"ZRANK": true, "ZREVRANK": true, cmdZScan: true, "ZRANDMEMBER": true, "ZINTER": true, "ZUNION": true,
	"ZDIFF": true, "ZINTERCARD": true,
	// Streams (XREAD is checked for BLOCK below).
	"XRANGE": true, "XREVRANGE": true, "XLEN": true, "XREAD": true,
	// Bits, HyperLogLog, geo.
	"BITCOUNT": true, "BITPOS": true, "GETBIT": true, "PFCOUNT": true,
	"GEOPOS": true, "GEODIST": true, "GEOHASH": true, "GEOSEARCH": true, "GEORADIUS_RO": true, "GEORADIUSBYMEMBER_RO": true,
	// Introspection.
	"INFO": true, "OBJECT ENCODING": true, "OBJECT FREQ": true, "OBJECT IDLETIME": true, "OBJECT REFCOUNT": true,
	"MEMORY USAGE": true, "PING": true, "ECHO": true, "TIME": true,
}

// redisNeverCommands are refused in both modes: they block, run code, change the
// connection or the server, or cost the whole server (KEYS). Write mode lifts the
// read allowlist, not this list.
var redisNeverCommands = map[string]bool{
	"EVAL": true, "EVALSHA": true, "EVAL_RO": true, "EVALSHA_RO": true, "FCALL": true, "FCALL_RO": true,
	"FUNCTION": true, "SCRIPT": true,
	"MULTI": true, "EXEC": true, "DISCARD": true, "WATCH": true, "UNWATCH": true,
	"SELECT": true, "AUTH": true, "HELLO": true, "CLIENT": true, "RESET": true, "QUIT": true,
	"READONLY": true, "READWRITE": true,
	"DEBUG": true, "MONITOR": true, "SYNC": true, "PSYNC": true,
	"SUBSCRIBE": true, "PSUBSCRIBE": true, "SSUBSCRIBE": true, "UNSUBSCRIBE": true, "PUNSUBSCRIBE": true, "SUNSUBSCRIBE": true,
	"BLPOP": true, "BRPOP": true, "BLMOVE": true, "BRPOPLPUSH": true, "BLMPOP": true,
	"BZPOPMIN": true, "BZPOPMAX": true, "BZMPOP": true, "WAIT": true, "WAITAOF": true,
	"SHUTDOWN": true, "REPLICAOF": true, "SLAVEOF": true, "FAILOVER": true,
	"MODULE": true, "ACL": true, "MIGRATE": true, "CONFIG": true, "CLUSTER": true,
	"FLUSHALL": true, "FLUSHDB": true, "SAVE": true, "BGSAVE": true, "BGREWRITEAOF": true,
	"KEYS": true, "SLOWLOG": true, "LATENCY": true, "COMMAND": true,
}

// redisCountedScans are the cursor commands whose COUNT argument is bounded.
var redisCountedScans = []string{cmdScan, cmdSScan, cmdHScan, cmdZScan}

// Command names that more than one place compares.
const (
	cmdGet        = "GET"
	cmdScan       = "SCAN"
	cmdSScan      = "SSCAN"
	cmdHScan      = "HSCAN"
	cmdZScan      = "ZSCAN"
	cmdHGetAll    = "HGETALL"
	cmdXRead      = "XREAD"
	cmdXReadGroup = "XREADGROUP"
)

// maxScanCount bounds a SCAN COUNT: a larger hint makes one call walk a big keyspace.
const maxScanCount = 1000

// redisBlockingHint explains a refused command.
const redisBlockingHint = "this command blocks, runs code or changes the connection or the server, so this server never runs it"

// redisShape refuses a command that is empty or too large.
func redisShape(args []string) error {
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return invalid("the command is empty; pass the command and its arguments as an array, for example: {\"command\":[\"GET\",\"user:1\"]}")
	}

	if len(args) > maxCommandArgs {
		return invalid("a command takes at most %d arguments", maxCommandArgs)
	}

	total := 0
	for _, a := range args {
		total += len(a)
	}

	if total > maxQueryBytes {
		return invalid("the command is longer than %d bytes", maxQueryBytes)
	}

	return nil
}

// redisNeverAllowed refuses the commands both modes refuse: the never list,
// a blocking stream read and an unbounded SCAN COUNT.
func redisNeverAllowed(name string, args []string) error {
	if redisNeverCommands[name] {
		return invalid("%s is refused: %s", name, redisBlockingHint)
	}

	// XREAD and XREADGROUP block with BLOCK, in either mode.
	if (name == cmdXRead || name == cmdXReadGroup) && hasToken(args[1:], "BLOCK") {
		return invalid("%s with BLOCK is refused: %s", name, redisBlockingHint)
	}

	if slices.Contains(redisCountedScans, name) {
		return checkScanCount(args[1:])
	}

	return nil
}

// checkRedis validates a Redis command for mode and returns its upper-case name
// (with the subcommand for the two-word entries).
func checkRedis(args []string, mode Mode) (name string, err error) {
	if err := redisShape(args); err != nil {
		return "", err
	}

	name = strings.ToUpper(args[0])

	if err := redisNeverAllowed(name, args); err != nil {
		return "", err
	}

	if mode == ModeWrite {
		return name, nil
	}

	key := name
	if len(args) > 1 {
		key = name + " " + strings.ToUpper(args[1])
	}

	switch {
	case redisReadCommands[key]:
		return key, nil
	case redisReadCommands[name]:
		return name, nil
	default:
		return "", invalid("this command is not a read command, so read mode refuses it; for a change, ask the user, then call again with mode \"write\"")
	}
}

func hasToken(args []string, token string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return strings.EqualFold(a, token) })
}

// checkScanCount refuses a COUNT hint above maxScanCount.
func checkScanCount(args []string) error {
	for i := 0; i+1 < len(args); i++ {
		if !strings.EqualFold(args[i], "COUNT") {
			continue
		}

		n := 0

		for _, c := range args[i+1] {
			if c < '0' || c > '9' {
				return invalid("COUNT must be a number")
			}

			n = n*10 + int(c-'0')
			if n > maxScanCount {
				return invalid("COUNT is at most %d: page with the returned cursor instead", maxScanCount)
			}
		}
	}

	return nil
}
