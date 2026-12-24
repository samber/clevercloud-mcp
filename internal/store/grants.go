package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// ErrNoGrant reports that a user has no grant for a client.
var ErrNoGrant = errors.New("store: no grant")

// itemKinds lists the grant lists in the order they are written and read; the
// kind column holds the grants.Kind value.
var itemKinds = []grants.Kind{grants.KindOrg, grants.KindApp, grants.KindAddon}

func validGrant(g grants.Grant) error {
	switch {
	case g.UserID == "":
		return errors.New("store: grant: empty user id")
	case g.ClientID == "":
		return errors.New("store: grant: empty client id")
	case g.Access != grants.AccessRead && g.Access != grants.AccessWrite:
		return fmt.Errorf("store: grant: invalid access %q", g.Access)
	case g.OrgMode != grants.ModeAll && g.OrgMode != grants.ModeOnly:
		return fmt.Errorf("store: grant: invalid org mode %q", g.OrgMode)
	case g.ResourceMode != grants.ModeAll && g.ResourceMode != grants.ModeOnly:
		return fmt.Errorf("store: grant: invalid resource mode %q", g.ResourceMode)
	}

	return validGrantLists(g)
}

// validGrantLists checks the database switches and the listed ids.
func validGrantLists(g grants.Grant) error {
	for _, e := range grants.Engines {
		if read, write := g.DatabaseSwitches(e); write && !read {
			return fmt.Errorf("store: grant: %s write switch without its read switch", e)
		}
	}

	for _, list := range [][]string{g.Orgs, g.Apps, g.Addons} {
		if slices.Contains(list, "") {
			return errors.New("store: grant: empty item id")
		}
	}

	return nil
}

func grantList(g grants.Grant, kind grants.Kind) []string {
	switch kind {
	case grants.KindOrg:
		return g.Orgs
	case grants.KindApp:
		return g.Apps
	case grants.KindAddon:
		return g.Addons
	default:
		return nil
	}
}

// deleteGrantItems removes the items of one grant; callers run it before the
// grant row so the composite foreign key never sees an orphan.
func deleteGrantItems(ctx context.Context, tx *sql.Tx, userID, clientID string) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM grant_items WHERE user_id = ? AND client_id = ?`, userID, clientID); err != nil {
		return fmt.Errorf("store: delete grant items: %w", err)
	}

	return nil
}

// SaveGrant replaces the grant of (g.UserID, g.ClientID) and its items in one
// transaction: on any error the previous grant is untouched. It refuses an
// invalid grant or an unknown user without writing. Duplicate ids in a list
// collapse to the first occurrence; list order is kept.
func (s *Store) SaveGrant(ctx context.Context, g grants.Grant) (err error) {
	if err := validGrant(g); err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: save grant: begin: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	if err := deleteGrantItems(ctx, tx, g.UserID, g.ClientID); err != nil {
		return err
	}

	now := s.now().Unix()

	// created_at is kept on replace: it dates the first connection.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO grants (user_id, client_id, access, org_mode, resource_mode, metrics_enabled,
			billing_enabled, delete_enabled, s3_list_enabled, s3_get_enabled, s3_write_enabled,
			postgres_read, postgres_write, mysql_read, mysql_write, redis_read, redis_write, redis_plaintext, accept_self_signed, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (user_id, client_id) DO UPDATE SET
			access = excluded.access, org_mode = excluded.org_mode,
			resource_mode = excluded.resource_mode, metrics_enabled = excluded.metrics_enabled,
			billing_enabled = excluded.billing_enabled, delete_enabled = excluded.delete_enabled,
			s3_list_enabled = excluded.s3_list_enabled, s3_get_enabled = excluded.s3_get_enabled,
			s3_write_enabled = excluded.s3_write_enabled,
			postgres_read = excluded.postgres_read, postgres_write = excluded.postgres_write,
			mysql_read = excluded.mysql_read, mysql_write = excluded.mysql_write,
			redis_read = excluded.redis_read, redis_write = excluded.redis_write,
			redis_plaintext = excluded.redis_plaintext, accept_self_signed = excluded.accept_self_signed`,
		g.UserID, g.ClientID, string(g.Access), string(g.OrgMode), string(g.ResourceMode), g.MetricsEnabled,
		g.BillingEnabled, g.DeleteEnabled, g.S3ListEnabled, g.S3GetEnabled, g.S3WriteEnabled,
		g.PostgresRead, g.PostgresWrite, g.MySQLRead, g.MySQLWrite, g.RedisRead, g.RedisWrite, g.RedisPlaintext, g.AcceptSelfSigned, now); err != nil {
		return fmt.Errorf("store: save grant: %w", err)
	}

	for _, kind := range itemKinds {
		for pos, id := range grantList(g, kind) {
			// Position is the index in the input, so a collapsed duplicate leaves a gap; order is unaffected.
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO grant_items (user_id, client_id, kind, item_id, position, created_at)
				VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (user_id, client_id, kind, item_id) DO NOTHING`,
				g.UserID, g.ClientID, string(kind), id, pos, now); err != nil {
				return fmt.Errorf("store: save grant items: %w", err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: save grant: commit: %w", err)
	}

	return nil
}

// GrantFor returns the grant of a user for a client, or ErrNoGrant. Empty
// lists are nil. The row and its items are read in one transaction: a
// SaveGrant committing between two plain reads would pair the row of one
// selection with the items of another, a grant nobody approved. An item of an
// unknown kind fails the read.
func (s *Store) GrantFor(ctx context.Context, userID, clientID string) (g grants.Grant, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return grants.Grant{}, fmt.Errorf("store: load grant: begin: %w", err)
	}

	// Read-only: rollback ends the transaction; a commit would add nothing.
	defer func() { err = errors.Join(err, ignoreTxDone(tx.Rollback())) }()

	return grantFor(ctx, tx, userID, clientID)
}

// ignoreTxDone drops the error of a rollback on a finished transaction.
func ignoreTxDone(err error) error {
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}

	return err
}

func grantFor(ctx context.Context, tx *sql.Tx, userID, clientID string) (g grants.Grant, err error) {
	g = grants.Grant{UserID: userID, ClientID: clientID}

	var access, orgMode, resourceMode string

	err = tx.QueryRowContext(ctx, `
		SELECT access, org_mode, resource_mode, metrics_enabled, billing_enabled, delete_enabled,
			s3_list_enabled, s3_get_enabled, s3_write_enabled,
			postgres_read, postgres_write, mysql_read, mysql_write, redis_read, redis_write, redis_plaintext, accept_self_signed FROM grants
		WHERE user_id = ? AND client_id = ?`, userID, clientID).
		Scan(&access, &orgMode, &resourceMode, &g.MetricsEnabled, &g.BillingEnabled, &g.DeleteEnabled,
			&g.S3ListEnabled, &g.S3GetEnabled, &g.S3WriteEnabled,
			&g.PostgresRead, &g.PostgresWrite, &g.MySQLRead, &g.MySQLWrite, &g.RedisRead, &g.RedisWrite, &g.RedisPlaintext, &g.AcceptSelfSigned)
	if errors.Is(err, sql.ErrNoRows) {
		return grants.Grant{}, ErrNoGrant
	}

	if err != nil {
		return grants.Grant{}, fmt.Errorf("store: load grant: %w", err)
	}

	g.Access, g.OrgMode, g.ResourceMode = grants.Access(access), grants.Mode(orgMode), grants.Mode(resourceMode)

	rows, err := tx.QueryContext(ctx, `
		SELECT kind, item_id FROM grant_items
		WHERE user_id = ? AND client_id = ? ORDER BY kind, position`, userID, clientID)
	if err != nil {
		return grants.Grant{}, fmt.Errorf("store: load grant items: %w", err)
	}

	defer func() { err = errors.Join(err, rows.Close()) }()

	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			return grants.Grant{}, fmt.Errorf("store: load grant items: %w", err)
		}

		switch grants.Kind(kind) {
		case grants.KindOrg:
			g.Orgs = append(g.Orgs, id)
		case grants.KindApp:
			g.Apps = append(g.Apps, id)
		case grants.KindAddon:
			g.Addons = append(g.Addons, id)
		default:
			return grants.Grant{}, fmt.Errorf("store: load grant items: unknown kind %q", kind)
		}
	}

	if err := rows.Err(); err != nil {
		return grants.Grant{}, fmt.Errorf("store: load grant items: %w", err)
	}

	return g, nil
}

// DeleteGrant removes one grant and its items, and returns how many grants the
// user still has. Deleting an absent grant is not an error.
func (s *Store) DeleteGrant(ctx context.Context, userID, clientID string) (remaining int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: delete grant: begin: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	if err := deleteGrantItems(ctx, tx, userID, clientID); err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM grants WHERE user_id = ? AND client_id = ?`, userID, clientID); err != nil {
		return 0, fmt.Errorf("store: delete grant: %w", err)
	}

	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM grants WHERE user_id = ?`, userID).Scan(&remaining); err != nil {
		return 0, fmt.Errorf("store: delete grant: count: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: delete grant: commit: %w", err)
	}

	return remaining, nil
}

// DeleteClientGrants removes every grant of a client, for all users, with
// their items. It is used when the client is revoked.
func (s *Store) DeleteClientGrants(ctx context.Context, clientID string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: delete client grants: begin: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	if _, err := tx.ExecContext(ctx, `DELETE FROM grant_items WHERE client_id = ?`, clientID); err != nil {
		return fmt.Errorf("store: delete client grant items: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM grants WHERE client_id = ?`, clientID); err != nil {
		return fmt.Errorf("store: delete client grants: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: delete client grants: commit: %w", err)
	}

	return nil
}

// DeleteOrphanGrants removes the grants, with their items, of clients that have
// no row in the authorization server's client table, and returns how many
// grants it removed. The client purge runs in the authorization server's own
// transaction, which this store cannot join (an app transaction never spans a
// call into it), so the grants of a purged client are swept right after.
// A grant is never read for a client that does not exist, and a client
// re-created under the same id selects again and replaces its grant, so a
// grant swept late or kept for a re-created client is harmless.
func (s *Store) DeleteOrphanGrants(ctx context.Context) (n int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: delete orphan grants: begin: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	const orphan = ` WHERE client_id NOT IN (SELECT id FROM auth_clients)`

	// Items before their grants: the composite foreign key has no ON DELETE action.
	if _, err := tx.ExecContext(ctx, `DELETE FROM grant_items`+orphan); err != nil {
		return 0, fmt.Errorf("store: delete orphan grant items: %w", err)
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM grants`+orphan)
	if err != nil {
		return 0, fmt.Errorf("store: delete orphan grants: %w", err)
	}

	removed, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete orphan grants: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: delete orphan grants: commit: %w", err)
	}

	return int(removed), nil
}

// AddGrantItem adds one application or add-on id to the grant of (userID,
// clientID), after the ids already listed, and leaves everything else of the
// grant as it is. It is how a resource the connection created joins a selection
// of "Only these": the grant is not replaced, so a selection saved at the same
// moment by a reconnection is not overwritten. An id already listed is kept as it
// is. It answers ErrNoGrant when the connection has no grant, and refuses an
// empty id or a kind other than application or add-on without writing.
func (s *Store) AddGrantItem(ctx context.Context, userID, clientID string, kind grants.Kind, id string) (err error) {
	if id == "" || (kind != grants.KindApp && kind != grants.KindAddon) {
		return errors.New("store: add grant item: invalid item")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: add grant item: begin: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM grants WHERE user_id = ? AND client_id = ?`, userID, clientID).Scan(&exists); err != nil {
		return fmt.Errorf("store: add grant item: read grant: %w", err)
	}

	if exists == 0 {
		return ErrNoGrant
	}

	// The next position is one past the highest of this kind, so reads keep the
	// order the ids were listed in.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO grant_items (user_id, client_id, kind, item_id, position, created_at)
		VALUES (?, ?, ?, ?,
			(SELECT COALESCE(MAX(position) + 1, 0) FROM grant_items WHERE user_id = ? AND client_id = ? AND kind = ?),
			?)
		ON CONFLICT (user_id, client_id, kind, item_id) DO NOTHING`,
		userID, clientID, string(kind), id, userID, clientID, string(kind), s.now().Unix()); err != nil {
		return fmt.Errorf("store: add grant item: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: add grant item: commit: %w", err)
	}

	return nil
}
