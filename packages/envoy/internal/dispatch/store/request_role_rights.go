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

// changesRights finds a migration after which the two roles can differ. A new table, view or sequence gives both the same
// default rights, a new function is PUBLIC's, and one that is replaced keeps the rights that it had.
var changesRights = regexp.MustCompile(`(?i)\b(grant|revoke|privileges|policy|row level security)\b`)

// equalRequestRolesSQL gives OpenRole the rights that RequestRole has by now, and the policy that opens each table with
// row security. A migration older than the function leaves nothing to do.
const equalRequestRolesSQL = `do $$
begin
  if to_regprocedure('public.dispatch_equal_request_roles()') is not null then
    perform public.dispatch_equal_request_roles();
  end if;
end
$$`

// servesRequests says of a table, c, that a policy for RequestRole has a rule other than false.
const servesRequests = `exists (select from pg_catalog.pg_policy rule where rule.polrelid = c.oid and rule.polpermissive
	and to_regrole('` + RequestRole + `')::oid = any(rule.polroles)
	and false = any(array[public.dispatch_rule_is_false(rule.polqual), public.dispatch_rule_is_false(rule.polwithcheck)]))`

// hiddenFromOpenRoleSQL finds the tables that show a request a row and OpenRole none.
const hiddenFromOpenRoleSQL = `select coalesce(array_agg(c.relname::text order by c.relname), '{}') from pg_catalog.pg_class c
	where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relrowsecurity
		and has_any_column_privilege(to_regrole('` + RequestRole + `')::oid, c.oid, 'SELECT')
		and ` + servesRequests + `
		and not exists (select from pg_catalog.pg_policy rule
			where rule.polrelid = c.oid and to_regrole('` + OpenRole + `')::oid = any(rule.polroles))`

// equalRequestRoles runs in the transaction of each migration that changesRights finds, once the database has recorded
// openRoleMigration: a server of an earlier release works as OpenRole while the migrations of a later one run.
func equalRequestRoles(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, equalRequestRolesSQL, pgx.QueryExecModeExec); err != nil {
		return fmt.Errorf("give %s the rights of %s: %w", OpenRole, RequestRole, err)
	}
	return nil
}

// finishRequestRoles ends each run, also one with nothing to apply, so that it repairs a right that was given or taken by
// hand. The run that makes OpenRole has no other call.
func (s *Store) finishRequestRoles(ctx context.Context, locking pgmigrate.Locking) error {
	return locking.RetryTableLockTimeouts(ctx, "the runner's step on the rights of "+OpenRole, "pg_policy", func(ctx context.Context) error {
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			var made bool
			if err := tx.QueryRow(ctx, `select to_regprocedure('public.dispatch_equal_request_roles()') is not null`, pgx.QueryExecModeExec).Scan(&made); err != nil {
				return fmt.Errorf("read whether the database makes the rights of %s equal: %w", OpenRole, err)
			}
			if !made {
				return nil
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
