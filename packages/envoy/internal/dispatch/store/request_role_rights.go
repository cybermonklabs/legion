package store

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const openRoleMigration = 20261229080400

var changesRights = regexp.MustCompile(`(?i)\b(grant|revoke|privileges|policy|row level security)\b`)

var (
	everyRowRule  = regexp.MustCompile(`(?m)^ *alter table only public\.(\w+) enable row level security;\n *create policy dispatch_every_row on public\.(\w+) using \(true\);\n`)
	readLoginRule = regexp.MustCompile(`(?m)^ *create policy dispatch_read_login on public\.\w+ as restrictive for select to dispatch_reader, dispatch_row_limited\n[^;]*;\n`)
)

// changesRequestRights says whether a migration can leave the two request roles with different rights. The rules of the
// read-only login cannot: its own policy reaches no request role, and dispatch_every_row admits both of them in the
// transaction that puts its table under row security. They are known by their exact text, and any other text counts as a
// change, since a step left out wrongly would show only where a server works as the other role.
func changesRequestRights(sql string) bool {
	rest := everyRowRule.ReplaceAllStringFunc(sql, func(rule string) string {
		if tables := everyRowRule.FindStringSubmatch(rule); tables[1] != tables[2] {
			return rule
		}
		return ""
	})
	return changesRights.MatchString(readLoginRule.ReplaceAllString(rest, ""))
}

const equalRequestRolesSQL = `do $$
begin
  if to_regprocedure('public.dispatch_equal_request_roles()') is not null then
    perform public.dispatch_equal_request_roles();
  end if;
end
$$`

const policyServesRequests = `exists (select from pg_catalog.pg_policy rule where rule.polrelid = c.oid and rule.polpermissive
	and to_regrole('` + RequestRole + `')::oid = any(rule.polroles)
	and false = any(array[public.dispatch_rule_is_false(rule.polqual), public.dispatch_rule_is_false(rule.polwithcheck)]))`

const hiddenFromOpenRoleSQL = `select coalesce(array_agg(c.relname::text order by c.relname), '{}') from pg_catalog.pg_class c
	where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relrowsecurity
		and has_any_column_privilege(to_regrole('` + RequestRole + `')::oid, c.oid, 'SELECT')
		and ` + policyServesRequests + `
		and not exists (select from pg_catalog.pg_policy rule
			where rule.polrelid = c.oid and to_regrole('` + OpenRole + `')::oid = any(rule.polroles))`

func equalRequestRoles(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, equalRequestRolesSQL, pgx.QueryExecModeExec); err != nil {
		return fmt.Errorf("give %s the rights of %s: %w", OpenRole, RequestRole, err)
	}
	return nil
}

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
