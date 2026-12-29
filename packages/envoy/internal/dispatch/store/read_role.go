package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	switch state := ReadSQLState(err); {
	case state.Is(pgerrcode.DuplicateObject, pgerrcode.UniqueViolation):
		return nil
	case state.Is(pgerrcode.InsufficientPrivilege):
		slog.Info("dispatch: this login may not make the read role, so the runner leaves it to the deployment",
			"role", role)
		return nil
	}
	return fmt.Errorf("make the read role %s: %w", role, err)
}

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
			if err := tx.QueryRow(ctx, readRoleVersionColumnsUnread, pgx.QueryExecModeExec, s.theReadRole(), readRoleVersionColumns).Scan(&unread); err != nil {
				return fmt.Errorf("read the columns of %s that %s cannot read: %w", versionTable, s.theReadRole(), err)
			}
			if unread == "" {
				return nil
			}
			if _, err := tx.Exec(ctx, "grant select ("+unread+") on "+versionTable+" to "+pgx.Identifier{s.theReadRole()}.Sanitize(), pgx.QueryExecModeExec); err != nil {
				return fmt.Errorf("grant %s the columns of %s: %w", s.theReadRole(), versionTable, err)
			}
			return nil
		})
	})
}
