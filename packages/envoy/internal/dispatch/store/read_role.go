package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const readRole = "dispatch_reader"

var readRoleVersionColumns = slices.Concat([]string{"version", "applied_at"}, pgmigrate.IdentityColumnNames)

const readRoleVersionColumnsUnread = `
select coalesce(pg_catalog.string_agg(pg_catalog.quote_ident(a.attname), ', ' order by a.attnum), '')
  from pg_catalog.pg_attribute a
  cross join (select pg_catalog.to_regrole($1) as oid) r
 where r.oid is not null
   and a.attrelid = '` + versionTable + `'::pg_catalog.regclass and a.attnum > 0 and not a.attisdropped
   and a.attname::text = any ($2::text[])
   and case when r.oid is null then false
            else not pg_catalog.has_column_privilege(r.oid, a.attrelid, a.attnum, 'SELECT') end`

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
