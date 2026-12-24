package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const readRole = "dispatch_reader"

// readRoleVersionColumns are the columns of the version table that readRole reads. They are named,
// so a column added to the table later is unreadable to the role until it is named here.
var readRoleVersionColumns = slices.Concat([]string{"version", "applied_at"}, pgmigrate.IdentityColumnNames)

// readRoleVersionColumnsUnread lists the named columns the role cannot read yet. The runner grants
// only those: a GRANT that changes nothing still rewrites each column's catalog row on every boot.
const readRoleVersionColumnsUnread = `
select coalesce(pg_catalog.string_agg(pg_catalog.quote_ident(a.attname), ', ' order by a.attnum), '')
  from pg_catalog.pg_attribute a
  cross join (select pg_catalog.to_regrole($1) as oid) r
 where r.oid is not null
   and a.attrelid = '` + versionTable + `'::pg_catalog.regclass and a.attnum > 0 and not a.attisdropped
   and a.attname::text = any ($2::text[])
   and case when r.oid is null then false
            else not pg_catalog.has_column_privilege(r.oid, a.attrelid, a.attnum, 'SELECT') end`

// grantVersionTable grants readRole the named columns of the version table, which the runner makes
// rather than a migration. It runs after the run's migrations, since 20261224052013 takes every
// table grant of the role away first, and it grants nothing where the role does not exist.
func (s *Store) grantVersionTable(ctx context.Context, locking pgmigrate.Locking) error {
	return locking.RetryVersionTableLockTimeouts(ctx, versionTable, func(ctx context.Context) error {
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			var unread string
			if err := tx.QueryRow(ctx, readRoleVersionColumnsUnread, pgx.QueryExecModeExec, readRole, readRoleVersionColumns).Scan(&unread); err != nil {
				return fmt.Errorf("read the columns of %s that %s cannot read: %w", versionTable, readRole, err)
			}
			if unread == "" {
				return nil
			}
			if _, err := tx.Exec(ctx, "grant select ("+unread+") on "+versionTable+" to "+readRole, pgx.QueryExecModeExec); err != nil {
				return fmt.Errorf("grant %s the columns of %s: %w", readRole, versionTable, err)
			}
			return nil
		})
	})
}
