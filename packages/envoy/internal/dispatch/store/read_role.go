package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const readRole = "dispatch_reader"

var readRoleRunnerColumns = []struct {
	table   string
	columns []string
}{
	{versionTable, slices.Concat([]string{"version", "applied_at"}, pgmigrate.IdentityColumnNames)},
	{declarationsTable, []string{"version", "schema", "table_name", "index_name", "unique_build", "owed_since"}},
}

const readRoleRunnerColumnsUnread = `
select coalesce(pg_catalog.string_agg(pg_catalog.quote_ident(a.attname), ', ' order by a.attnum), '')
  from pg_catalog.pg_attribute a
  cross join (select pg_catalog.to_regrole($1) as oid) r
 where r.oid is not null
   and a.attrelid = $3::regclass and a.attnum > 0 and not a.attisdropped
   and a.attname::text = any ($2::text[])
   and case when r.oid is null then false
            else not pg_catalog.has_column_privilege(r.oid, a.attrelid, a.attnum, 'SELECT') end
   and pg_catalog.has_column_privilege(a.attrelid, a.attnum, 'SELECT WITH GRANT OPTION')`

func (s *Store) grantRunnerTables(ctx context.Context, locking pgmigrate.Locking) error {
	return locking.RetryTableLockTimeouts(ctx, "grant the read role's runner columns", versionTable+", "+declarationsTable, func(ctx context.Context) error {
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			for _, runner := range readRoleRunnerColumns {
				var unread string
				if err := tx.QueryRow(ctx, readRoleRunnerColumnsUnread, pgx.QueryExecModeExec, readRole, runner.columns, runner.table).Scan(&unread); err != nil {
					return fmt.Errorf("read the columns of %s that %s cannot read: %w", runner.table, readRole, err)
				}
				if unread == "" {
					continue
				}
				if _, err := tx.Exec(ctx, "grant select ("+unread+") on "+runner.table+" to "+readRole, pgx.QueryExecModeExec); err != nil {
					return fmt.Errorf("grant %s the columns of %s: %w", readRole, runner.table, err)
				}
			}
			return nil
		})
	})
}
