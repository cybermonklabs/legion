package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// readRole is the role an operator's read-only login is a member of. Dispatch's migrations grant
// it each column it reads, by name (20261216054103_dispatch_reader_columns), and make it where it
// is missing.
const readRole = "dispatch_reader"

// grantVersionTable gives readRole SELECT on each column of the version table, which this runner
// makes rather than a migration, so that an operator reads which versions are applied as /healthz
// reports it (`select max(version) from schema_migrations`). It runs after the run's migrations,
// and not where prepareVersionTable makes the table: 20261216054103 takes every privilege the role
// holds on the schema's tables away before it grants their columns, this one's too. It names the
// table's columns as they stand, so a column the runner adds to it is granted at the next run, and
// only the columns the role cannot read yet: a GRANT that changes nothing still rewrites each
// column's catalog row, a write on every boot and on every clone of a test template
// (TestABootWithTheVersionTableGrantedWritesNoCatalogRow). It grants nothing where the role does
// not exist, which is a database migrated through a version below 20261216054103 on a server where
// no other database made the role. It runs under the migration key, in a pinned transaction of its
// own, and tries again after a lock timeout as the version table's preparation does.
func (s *Store) grantVersionTable(ctx context.Context, locking pgmigrate.Locking) error {
	return locking.RetryVersionTableLockTimeouts(ctx, versionTable, func(ctx context.Context) error {
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				do $$
				declare
				  missing text;
				begin
				  if not exists (select from pg_catalog.pg_roles where rolname = '`+readRole+`') then
				    return;
				  end if;
				  select pg_catalog.string_agg(pg_catalog.quote_ident(a.attname), ', ' order by a.attnum) into missing
				    from pg_catalog.pg_attribute a
				   where a.attrelid = '`+versionTable+`'::pg_catalog.regclass and a.attnum > 0 and not a.attisdropped
				     and not pg_catalog.has_column_privilege('`+readRole+`', a.attrelid, a.attnum, 'SELECT');
				  if missing is not null then
				    execute pg_catalog.format('grant select (%s) on `+versionTable+` to `+readRole+`', missing);
				  end if;
				end
				$$
			`); err != nil {
				return fmt.Errorf("grant %s the columns of %s: %w", readRole, versionTable, err)
			}
			return nil
		})
	})
}
