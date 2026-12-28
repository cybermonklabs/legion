package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const readDumpRole = "dispatch_dump_reader"

type partitionOf struct{ Root, Name string }

// unprotectedPartitionsSQL names each partition of a table with row security that is without row security or has other
// policies than its table: PostgreSQL applies the policies of a table only to a statement that names that table. It names
// too each partition on which readRole holds a right, or readDumpRole lacks the one that it holds on the table. It reads
// the text of no other policy, since pg_get_expr locks the table of the policy that it reads.
var unprotectedPartitionsSQL = `with pairs as materialized (
		select held.inhparent as root, held.inhrelid as part
		from pg_catalog.pg_inherits held join pg_catalog.pg_class root on root.oid = held.inhparent
		where root.relkind = 'p' and root.relnamespace = 'public'::regnamespace and root.relrowsecurity
	), rules as materialized (
		select p.polrelid, jsonb_agg(jsonb_build_array(p.polname, p.polcmd, p.polpermissive, p.polroles::text,
			pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)) order by p.polname) as stated
		from pg_catalog.pg_policy p
		where p.polrelid = any(array(select root from pairs union select part from pairs))
		group by p.polrelid
	)
	select root.relname::text, part.relname::text
	from pairs
	join pg_catalog.pg_class root on root.oid = pairs.root
	join pg_catalog.pg_class part on part.oid = pairs.part
	left join rules of_root on of_root.polrelid = root.oid
	left join rules of_part on of_part.polrelid = part.oid
	where not part.relrowsecurity or of_part.stated is distinct from of_root.stated
		or ` + heldByName("part", readRole) + `
		or ` + heldByName("root", readDumpRole) + ` and not ` + heldByName("part", readDumpRole) + `
	order by part.relname collate "C"`

func unprotectedPartitions(ctx context.Context, q Queryer) ([]partitionOf, error) {
	rows, err := q.Query(ctx, unprotectedPartitionsSQL)
	if err != nil {
		return nil, fmt.Errorf("list the unprotected partitions: %w", err)
	}
	partitions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[partitionOf])
	if err != nil {
		return nil, fmt.Errorf("list the unprotected partitions: %w", err)
	}
	return partitions, nil
}

func partitionsLeftOpen(ctx context.Context, q Queryer) ([]string, error) {
	partitions, err := unprotectedPartitions(ctx, q)
	if err != nil {
		return nil, err
	}
	left := make([]string, len(partitions))
	for i, partition := range partitions {
		left[i] = fmt.Sprintf("the partition %s of %s is open to requests: a running server of this release closes it", partition.Name, partition.Root)
	}
	return left, nil
}

// protectPartitions gives each unprotected partition the policies of its table. No migration can do that for good: while
// a release rolls out, a server of the release before can make one more partition after it.
func (s *Store) protectPartitions(ctx context.Context) error {
	var partitions []partitionOf
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if held, err := holdMeaningVectorPartitions(ctx, tx); err != nil || !held {
			return err
		}
		var err error
		partitions, err = unprotectedPartitions(ctx, tx)
		return err
	})
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		slog.Info("dispatch: partition protection timed out", "error", err)
		return nil
	}
	if err != nil {
		return err
	}
	for _, partition := range partitions {
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			if held, err := holdMeaningVectorPartitions(ctx, tx); err != nil || !held {
				return err
			}
			return protectPartition(ctx, tx, partition.Root, partition.Name)
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			slog.Info("dispatch: partition protection timed out", "partition", partition.Name, "error", err)
		} else if err != nil {
			slog.Error("dispatch: partition protection failed", "partition", partition.Name, "error", err)
		}
	}
	return ctx.Err()
}

// heldByName says that a login holds a right on relation itself, which its partitions do not give it.
func heldByName(relation, login string) string {
	return `(exists (select from aclexplode(` + relation + `.relacl) held where held.grantee = to_regrole('` + login + `')::oid)
		or exists (select from pg_attribute attribute, aclexplode(attribute.attacl) held
			where attribute.attrelid = ` + relation + `.oid and held.grantee = to_regrole('` + login + `')::oid))`
}

// protectPartition gives a partition the policies that its root has now, whichever migrations have run. A request role
// keeps a right on the partition only where the root gives it one, and readRole keeps none. readDumpRole gets a right that
// the root gives it, since pg_dump reads a partition by its name. While the root has no row security this changes nothing.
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
