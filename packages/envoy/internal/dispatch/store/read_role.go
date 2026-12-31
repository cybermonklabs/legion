package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const readRole = "dispatch_reader"

const readRoleMigration = 20261224052013

func (s *Store) theReadRole() string {
	if s.readRoleName != "" {
		return s.readRoleName
	}
	return readRole
}

const readRoleStands = "select exists (select from pg_catalog.pg_roles where rolname = $1)"

// ensureReadRole makes dispatch_reader, where the role is absent, on a database that records
// 20261224052013, before the runner applies a later migration, so a database restored into a
// server without the role migrates; a login that may not make roles stops there, before any
// migration. The runner does not make the role on a database that has not run 20261224052013:
// that migration makes the role when it runs, and so does a baseline that covers it.
func (s *Store) ensureReadRole(ctx context.Context, locking pgmigrate.Locking) error {
	role := s.theReadRole()
	return locking.RetryTableLockTimeouts(ctx, "the runner's step that makes the read role "+role, "pg_authid", func(ctx context.Context) error {
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			var stands bool
			if err := tx.QueryRow(ctx, readRoleStands, pgx.QueryExecModeExec, role).Scan(&stands); err != nil {
				return fmt.Errorf("read whether the read role %s stands: %w", role, err)
			}
			if stands {
				return nil
			}
			return makeReadRole(ctx, tx, role)
		})
	})
}

func makeReadRole(ctx context.Context, tx pgx.Tx, role string) error {
	child, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("open a savepoint to make the read role %s: %w", role, err)
	}
	_, err = child.Exec(ctx, "create role "+pgx.Identifier{role}.Sanitize()+" nologin", pgx.QueryExecModeExec)
	if err == nil {
		return child.Commit(ctx)
	}
	if rollbackErr := child.Rollback(ctx); rollbackErr != nil {
		return errors.Join(fmt.Errorf("make the read role %s: %w", role, err), rollbackErr)
	}
	if ReadSQLState(err).Is(pgerrcode.DuplicateObject, pgerrcode.UniqueViolation) {
		return nil
	}
	return fmt.Errorf("make the read role %s: %w", role, err)
}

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
   and a.attrelid = pg_catalog.to_regclass($3::text) and a.attnum > 0 and not a.attisdropped
   and a.attname::text = any ($2::text[])
   and case when r.oid is null then false
            else not pg_catalog.has_column_privilege(r.oid, a.attrelid, a.attnum, 'SELECT') end
   and pg_catalog.has_column_privilege(a.attrelid, a.attnum, 'SELECT WITH GRANT OPTION')`

func (s *Store) grantRunnerTables(ctx context.Context, locking pgmigrate.Locking) error {
	return locking.RetryVersionTableLockTimeouts(ctx, versionTable, func(ctx context.Context) error {
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			for _, runner := range readRoleRunnerColumns {
				var unread string
				if err := tx.QueryRow(ctx, readRoleRunnerColumnsUnread, pgx.QueryExecModeExec, s.theReadRole(), runner.columns, runner.table).Scan(&unread); err != nil {
					return fmt.Errorf("read the columns of %s that %s cannot read: %w", runner.table, s.theReadRole(), err)
				}
				if unread == "" {
					continue
				}
				if _, err := tx.Exec(ctx, "grant select ("+unread+") on "+runner.table+" to "+pgx.Identifier{s.theReadRole()}.Sanitize(), pgx.QueryExecModeExec); err != nil {
					return fmt.Errorf("grant %s the columns of %s: %w", s.theReadRole(), runner.table, err)
				}
			}
			return nil
		})
	})
}
