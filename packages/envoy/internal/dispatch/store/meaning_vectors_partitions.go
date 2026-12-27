package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const meaningVectorsPartitionAttachLockKey int64 = 0x4d56454350415254

const meaningVectorProjectHasPartition = `exists (
		  select 1 from pg_inherits h join pg_class c on c.oid=h.inhrelid
		   join pg_namespace n on n.oid=c.relnamespace
		  where h.inhparent='public.meaning_vectors'::regclass and n.nspname='public'
		    and c.relname=public.meaning_vectors_partition_name(p.key))`

// heldByName says that a login holds a right on relation itself, which its partitions do not give it.
func heldByName(relation, login string) string {
	return `(exists (select from aclexplode(` + relation + `.relacl) held where held.grantee = to_regrole('` + login + `')::oid)
		or exists (select from pg_attribute attribute, aclexplode(attribute.attacl) held
			where attribute.attrelid = ` + relation + `.oid and held.grantee = to_regrole('` + login + `')::oid))`
}

// unprotectedMeaningVectorPartitions reads the text of no policy but those of meaning_vectors and the partitions it
// judges, since pg_get_expr locks the table of the policy that it reads.
var unprotectedMeaningVectorPartitions = `with root as materialized (
		select c.oid, c.relacl, parted.partdefid from pg_class c join pg_partitioned_table parted on parted.partrelid = c.oid
		where c.oid = 'public.meaning_vectors'::regclass and c.relrowsecurity
	), parts as materialized (
		select c.oid, c.relname, c.relrowsecurity, c.relacl
		from root join pg_inherits h on h.inhparent = root.oid join pg_class c on c.oid = h.inhrelid
		where c.oid <> root.partdefid
	), rules as materialized (
		select p.polrelid, p.polname, p.polcmd, p.polpermissive, p.polroles,
			pg_get_expr(p.polqual, p.polrelid) as shown, pg_get_expr(p.polwithcheck, p.polrelid) as taken
		from pg_policy p where p.polrelid = any(array(select oid from root union all select oid from parts))
	)
	select part.relname::text from root cross join parts part
	where not part.relrowsecurity
	  or ` + heldByName("part", readRole) + `
	  or ` + heldByName("root", readDumpRole) + ` and not ` + heldByName("part", readDumpRole) + `
	  or exists (select polname, polcmd, polpermissive, polroles, shown, taken from rules where polrelid = root.oid
	    except select polname, polcmd, polpermissive, polroles, shown, taken from rules where polrelid = part.oid)
	  or exists (select polname, polcmd, polpermissive, polroles, shown, taken from rules where polrelid = part.oid
	    except select polname, polcmd, polpermissive, polroles, shown, taken from rules where polrelid = root.oid)
	order by part.relname`

// EnsureMeaningVectorPartitions gives each project whose key a name may hold (projectKeyUnnamed) a partition of
// meaning_vectors, and each partition the row security of meaning_vectors: Postgres applies a table's policies only to a
// statement that names that table.
// A partition that a release before this one made, also beside this one in a rollout, gets it on the next pass, and so
// does each partition after a migration changes the policies of meaning_vectors. The read login holds no right on a
// partition, so naming one before that pass gives it nothing.
func (s *Store) EnsureMeaningVectorPartitions(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `select p.key, public.meaning_vectors_partition_name(p.key)
		from public.projects p
		where not `+meaningVectorProjectHasPartition+` and not `+projectKeyUnnamed+`
		order by p.key`)
	if err != nil {
		return fmt.Errorf("list missing meaning vector partitions: %w", err)
	}
	type project struct{ key, table string }
	var missing []project
	for rows.Next() {
		var p project
		if err := rows.Scan(&p.key, &p.table); err != nil {
			rows.Close()
			return fmt.Errorf("scan missing meaning vector partitions: %w", err)
		}
		missing = append(missing, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("list missing meaning vector partitions: %w", err)
	}
	for _, p := range missing {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := s.finishMeaningVectorDrop(ctx, p.key)
		if err == nil {
			err = s.attachMeaningVectorPartition(ctx, p.key, p.table)
		}
		if err != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			if errors.Is(err, ErrMeaningVectorPartitionsBusy) || ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				slog.Info("dispatch: meaning vector partition attach timed out", "project", p.key, "error", err)
			} else {
				slog.Error("dispatch: meaning vector partition attach failed", "project", p.key, "error", err)
			}
		}
	}
	return s.protectMeaningVectorPartitions(ctx)
}

func (s *Store) protectMeaningVectorPartitions(ctx context.Context) error {
	var tables []string
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if held, err := holdMeaningVectorPartitions(ctx, tx); err != nil || !held {
			return err
		}
		rows, err := tx.Query(ctx, unprotectedMeaningVectorPartitions)
		if err != nil {
			return err
		}
		tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		slog.Info("dispatch: meaning vector partition protection timed out", "error", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("list unprotected meaning vector partitions: %w", err)
	}
	for _, table := range tables {
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			if held, err := holdMeaningVectorPartitions(ctx, tx); err != nil || !held {
				return err
			}
			return protectMeaningVectorPartition(ctx, tx, table)
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			slog.Info("dispatch: meaning vector partition protection timed out", "partition", table, "error", err)
		} else if err != nil {
			slog.Error("dispatch: meaning vector partition protection failed", "partition", table, "error", err)
		}
	}
	return ctx.Err()
}

// protectMeaningVectorPartition replaces the policies of a partition with those that meaning_vectors has now, whichever
// migrations have run. It does nothing while meaning_vectors has no row security.
func protectMeaningVectorPartition(ctx context.Context, tx pgx.Tx, table string) error {
	rows, err := tx.Query(ctx, `with root as (
			select c.oid, c.relacl from pg_class c where c.oid = 'public.meaning_vectors'::regclass and c.relrowsecurity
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
			select 5, '', format('grant select on public.%I to `+readDumpRole+`', $1::text) from root where `+heldByName("root", readDumpRole)+`
		)
		select statement from statements order by step, polname`, table)
	if err != nil {
		return fmt.Errorf("read the row security of meaning_vectors: %w", err)
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the row security of meaning_vectors: %w", err)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("protect the partition %s: %w", table, err)
		}
	}
	return nil
}

func (s *Store) attachMeaningVectorPartition(ctx context.Context, key, table string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		return attachMeaningVectorPartitionInTx(ctx, tx, key, table)
	})
}

// holdMeaningVectorPartitions reports whether this transaction is the one that may change the partitions. Another
// server's change makes it answer false at once, and the next pass does what is left.
func holdMeaningVectorPartitions(ctx context.Context, tx pgx.Tx) (bool, error) {
	if _, err := tx.Exec(ctx, `set local lock_timeout='500ms'`); err != nil {
		return false, err
	}
	var held bool
	err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, meaningVectorsPartitionAttachLockKey).Scan(&held)
	return held, err
}

func attachMeaningVectorPartitionInTx(ctx context.Context, tx pgx.Tx, key, table string) error {
	if _, err := tx.Exec(ctx, `set local lock_timeout='500ms'`); err != nil {
		return err
	}
	if held, err := holdMeaningVectorPartitions(ctx, tx); err != nil || !held {
		return err
	}
	var unnamed bool
	if err := tx.QueryRow(ctx, `select coalesce((select `+projectKeyUnnamed+` from public.projects p where p.key = $1), true)`, key).Scan(&unnamed); err != nil || unnamed {
		return err
	}
	var attached bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from pg_inherits h join pg_class c on c.oid=h.inhrelid
		join pg_namespace n on n.oid=c.relnamespace where h.inhparent='public.meaning_vectors'::regclass
		and n.nspname='public' and c.relname=$1)`, table).Scan(&attached); err != nil {
		return err
	}
	if attached {
		return nil
	}
	if _, err := tx.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		return err
	}
	var literal string
	if err := tx.QueryRow(ctx, `select quote_literal($1::text)`, key).Scan(&literal); err != nil {
		return err
	}
	child := pgx.Identifier{"public", table}.Sanitize()
	constraint := pgx.Identifier{table + "_project_check"}.Sanitize()
	if _, err := tx.Exec(ctx, `create table `+child+` (like public.meaning_vectors including all)`); err != nil {
		return err
	}
	if err := protectMeaningVectorPartition(ctx, tx, table); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `alter table `+child+` add constraint `+constraint+` check (project_key = `+literal+`)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `with moved as (delete from public.meaning_vectors_default where project_key=$1
		returning project_key, kind, id, owner_id, author_kind, model, embedding),
		copied as (insert into `+child+` (project_key, kind, id, owner_id, author_kind, model, embedding)
		  select * from moved returning kind, id)
		insert into public.meaning_vectors_owner_repairs (kind, owner_id)
		select distinct kind, case when kind = 'issue' then id else split_part(id, '#', 1) end from copied`, key); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `alter table public.meaning_vectors attach partition `+child+` for values in (`+literal+`)`)
	return err
}
