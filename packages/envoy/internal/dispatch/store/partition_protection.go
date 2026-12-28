package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const readDumpRole = "dispatch_dump_reader"

// heldByName says that a login holds a right on relation itself, which its partitions do not give it.
func heldByName(relation, login string) string {
	return `(exists (select from aclexplode(` + relation + `.relacl) held where held.grantee = to_regrole('` + login + `')::oid)
		or exists (select from pg_attribute attribute, aclexplode(attribute.attacl) held
			where attribute.attrelid = ` + relation + `.oid and held.grantee = to_regrole('` + login + `')::oid))`
}

// protectPartition gives a partition the policies that its root has now, whichever migrations have run. The root's
// own hold for no login that reads the partition by its name, as pg_dump does. RequestRole and OpenRole each keep a right
// on the partition only where the root gives them one. While the root has no row security this changes nothing.
//
// A policy of the root must not name a column of its row inside a subquery: PostgreSQL gives such a column back with
// the root's name before it, which the same policy on a partition cannot have.
func protectPartition(ctx context.Context, tx pgx.Tx, root, partition string) error {
	rows, err := tx.Query(ctx, `with root as (
			select c.oid, c.relacl from pg_class c where c.oid = format('public.%I', $2::text)::regclass and c.relrowsecurity
		), statements as (
			select 1 as step, held.polname, format('drop policy %I on public.%I', held.polname, $1::text) as statement
			from root, pg_policy held where held.polrelid = format('public.%I', $1::text)::regclass
			union all
			select 2, '', format('alter table only public.%I enable row level security', $1::text) from root
			union all
			select 3, rule.polname, format('create policy %I on public.%I as %s for %s to %s', rule.polname, $1::text,
				case when rule.polpermissive then 'permissive' else 'restrictive' end,
				case rule.polcmd when 'r' then 'select' when 'a' then 'insert' when 'w' then 'update' when 'd' then 'delete' else 'all' end,
				(select string_agg(case when role.id = 0 then 'public' else quote_ident(pg_get_userbyid(role.id)) end, ', ')
					from unnest(rule.polroles) role(id)))
				|| coalesce(' using (' || pg_get_expr(rule.polqual, rule.polrelid) || ')', '')
				|| coalesce(' with check (' || pg_get_expr(rule.polwithcheck, rule.polrelid) || ')', '')
			from root join pg_policy rule on rule.polrelid = root.oid
			union all
			select 4, '', format('revoke all on public.%I from `+readRole+`', $1::text) from root where to_regrole('`+readRole+`') is not null
			union all
			select 4, '', format('revoke all on public.%I from `+RequestRole+`', $1::text) from root
			where to_regrole('`+RequestRole+`') is not null and not `+heldByName("root", RequestRole)+`
			union all
			select 4, '', format('revoke all on public.%I from `+OpenRole+`', $1::text) from root
			where to_regrole('`+OpenRole+`') is not null and not `+heldByName("root", OpenRole)+`
			union all
			select 5, '', format('grant select on public.%I to `+readDumpRole+`', $1::text) from root where `+heldByName("root", readDumpRole)+`
		)
		select statement from statements order by step, polname`, partition, root)
	if err != nil {
		return fmt.Errorf("read the row security of %s: %w", root, err)
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the row security of %s: %w", root, err)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("protect the partition %s: %w", partition, err)
		}
	}
	return nil
}
