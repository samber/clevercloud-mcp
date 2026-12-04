// Package grants models the per-connection selection a user makes when they
// connect an MCP client: which organisations and resources the connection may
// reach, whether it may write, and whether it may query metrics.
//
// The package is pure policy. It imports no other internal package, so the
// Clever Cloud client wall, the store and the tool registry can all depend on
// it. Every decision fails closed: a zero-value Grant, an unknown mode, an
// unknown class or an empty identifier is refused.
package grants
