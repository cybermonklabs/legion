package store

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const openRoleMigration = 20261225163006

var changesRights = regexp.MustCompile(`(?i)\b(grant|revoke|privileges|policy|row level security)\b`)

const equalRequestRolesSQL = `do $$
begin
  if to_regprocedure('public.dispatch_equal_request_roles()') is not null then
    perform public.dispatch_equal_request_roles();
  end if;
end
$$`

const servesRequests = `exists (select from pg_catalog.pg_policy rule where rule.polrelid = c.oid and rule.polpermissive
	and to_regrole('` + RequestRole + `')::oid = any(rule.polroles)
	and 'false' <> any(array[pg_get_expr(rule.polqual, rule.polrelid), pg_get_expr(rule.polwithcheck, rule.polrelid)]))`

const hiddenFromOpenRoleSQL = `select coalesce(array_agg(c.relname::text order by c.relname), '{}') from pg_catalog.pg_class c
	where to_regprocedure('public.dispatch_equal_request_roles()') is not null
		and c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relrowsecurity
		and has_any_column_privilege(to_regrole('` + RequestRole + `')::oid, c.oid, 'SELECT')
		and ` + servesRequests + `
		and not exists (select from pg_catalog.pg_policy rule
			where rule.polrelid = c.oid and to_regrole('` + OpenRole + `')::oid = any(rule.polroles))`

func equalRequestRoles(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, equalRequestRolesSQL, pgx.QueryExecModeExec); err != nil {
		return fmt.Errorf("give %s the rights of %s: %w", OpenRole, RequestRole, err)
	}
	return nil
}

func (s *Store) finishRequestRoles(ctx context.Context, locking pgmigrate.Locking) error {
	return locking.RetryLockTimeouts(ctx, "the rights of "+OpenRole, func(ctx context.Context) error {
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			if err := equalRequestRoles(ctx, tx); err != nil {
				return err
			}
			var hidden []string
			if err := tx.QueryRow(ctx, hiddenFromOpenRoleSQL, pgx.QueryExecModeExec).Scan(&hidden); err != nil {
				return fmt.Errorf("read which tables have no policy for %s: %w", OpenRole, err)
			}
			if len(hidden) != 0 {
				return fmt.Errorf("a request may read %s, and no policy there admits %s, so a request that works as it would read no row", strings.Join(hidden, ", "), OpenRole)
			}
			return nil
		})
	})
}
