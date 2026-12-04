package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// initMigration is the app's only migration file.
const initMigration = "001_init.sql"

// TestStore_UnknownAuthMigrationRefused: a database recording an mcpauth/
// migration this binary does not embed is refused like an app one, and left
// as it was.
func TestStore_UnknownAuthMigrationRefused(t *testing.T) {
	t.Parallel()

	const newerMigration = "mcpauth/999_future.sql"

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db.sqlite")

	s, err := Open(ctx, path, mustKeyring(t, testKeyA))
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}

	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (?, 1)`, newerMigration); err != nil {
		t.Fatalf("record migration: %v", err)
	}

	before, err := s.appliedVersions(ctx)
	if err != nil {
		t.Fatalf("appliedVersions: %v", err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	_, err = Open(ctx, path, mustKeyring(t, testKeyA))
	if !errors.Is(err, ErrUnknownMigration) || !strings.Contains(err.Error(), newerMigration) {
		t.Fatalf("err = %v, want ErrUnknownMigration naming %s", err, newerMigration)
	}

	raw, err := sql.Open(driverName, path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}

	t.Cleanup(func() {
		if err := raw.Close(); err != nil {
			t.Errorf("close raw: %v", err)
		}
	})

	got, err := (&Store{db: raw}).appliedVersions(ctx)
	if err != nil {
		t.Fatalf("appliedVersions after refusal: %v", err)
	}

	if !slices.Equal(got, before) {
		t.Errorf("schema_migrations after refusal = %v, want unchanged %v", got, before)
	}
}

// openRawAppSchema creates the database at path with the app schema applied
// and recorded, plus an extra recorded version, and none of the mcpauth/ ones.
func openRawAppSchema(t *testing.T, path, extraVersion string) *sql.DB {
	t.Helper()

	ctx := context.Background()

	raw, err := sql.Open(driverName, path+dsnPragmas)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}

	t.Cleanup(func() {
		if err := raw.Close(); err != nil {
			t.Errorf("close raw: %v", err)
		}
	})

	if _, err := raw.ExecContext(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL) STRICT`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}

	body, err := migrationsFS.ReadFile(migrationsDir + "/" + initMigration)
	if err != nil {
		t.Fatalf("read %s: %v", initMigration, err)
	}

	if _, err := raw.ExecContext(ctx, string(body)); err != nil {
		t.Fatalf("apply %s: %v", initMigration, err)
	}

	for _, version := range []string{initMigration, extraVersion} {
		if _, err := raw.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, applied_at) VALUES (?, 1)`, version); err != nil {
			t.Fatalf("record migration %s: %v", version, err)
		}
	}

	return raw
}

// TestOpen_UnknownMigrationRefusedBeforeAnyMigration: a database holding the
// app schema but no mcpauth/ version, that records an unknown one, is
// refused before mcpauth.Migrate runs, so the refused file gains no auth_
// table and no mcpauth/ version.
func TestOpen_UnknownMigrationRefusedBeforeAnyMigration(t *testing.T) {
	t.Parallel()

	const (
		// authVersionPrefix starts every version mcpauth.Migrate records.
		authVersionPrefix = "mcpauth/"
		// futureAuthMigration stands for a version only a newer build embeds.
		futureAuthMigration = authVersionPrefix + "999_future.sql"
	)

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db.sqlite")
	raw := openRawAppSchema(t, path, futureAuthMigration)

	if _, err := Open(ctx, path, mustKeyring(t, testKeyA)); !errors.Is(err, ErrUnknownMigration) {
		t.Fatalf("err = %v, want ErrUnknownMigration", err)
	}

	var authTables int
	if err := raw.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name LIKE 'auth\_%' ESCAPE '\'`).Scan(&authTables); err != nil {
		t.Fatalf("count auth tables: %v", err)
	}

	if authTables != 0 {
		t.Errorf("refused database holds %d auth_ tables, want 0", authTables)
	}

	// appliedVersions reads only the store's db, here the raw connection.
	applied, err := (&Store{db: raw}).appliedVersions(ctx)
	if err != nil {
		t.Fatalf("appliedVersions: %v", err)
	}

	var authVersions []string

	for _, v := range applied {
		if strings.HasPrefix(v, authVersionPrefix) {
			authVersions = append(authVersions, v)
		}
	}

	if !slices.Equal(authVersions, []string{futureAuthMigration}) {
		t.Errorf("mcpauth/ versions = %v, want only %s", authVersions, futureAuthMigration)
	}
}

// TestOpen_RunsAuthMigrationsBeforeTheApps pins the order the app's migrations
// rely on: they may build on the authorization server's tables, so every
// mcpauth/ version is recorded before the first app version.
func TestOpen_RunsAuthMigrationsBeforeTheApps(t *testing.T) {
	t.Parallel()

	s := openTemp(t)

	rows, err := s.db.QueryContext(context.Background(), `SELECT version FROM schema_migrations ORDER BY rowid`)
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}

	defer func() { _ = rows.Close() }()

	var versions []string

	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan: %v", err)
		}

		versions = append(versions, v)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}

	lastAuth, firstApp := -1, len(versions)

	for i, v := range versions {
		if strings.HasPrefix(v, "mcpauth/") {
			lastAuth = i
		} else if i < firstApp {
			firstApp = i
		}
	}

	if lastAuth < 0 || firstApp == len(versions) {
		t.Fatalf("versions = %v, want both mcpauth/ and app migrations", versions)
	}

	if lastAuth > firstApp {
		t.Errorf("versions = %v: an mcpauth/ migration is recorded after an app migration", versions)
	}
}
