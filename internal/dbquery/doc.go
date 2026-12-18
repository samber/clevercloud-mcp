// Package dbquery runs one query on a customer's database add-on: it opens a
// connection, runs a single statement or command, shapes the answer into one
// generic Result and closes the connection. Nothing is pooled or cached: the
// credentials live in memory for the length of one call.
//
// Three engines are served, PostgreSQL, MySQL and Redis. A call has a mode. In
// read mode the caller passes a read-only database user (PostgreSQL, MySQL) and
// the package adds guardrails on top (a read-only transaction, a keyword check for
// SQL, an allowlist of commands for Redis); in write mode it runs the owner's
// statement as given. The guardrails are defence in depth: where a read-only user
// exists it is the privilege boundary, and Redis, which has none, relies on its
// allowlist alone.
//
// Errors never carry credentials, host names or row values: see Error.
package dbquery
