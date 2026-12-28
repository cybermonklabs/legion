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

// meaningVectorPartitionMustGo says that no name may hold the key of the project p and that its partition still stands. It
// asks for the table by its name, because a move that stopped halfway leaves it detached.
const meaningVectorPartitionMustGo = projectKeyUnnamed + ` and exists (select from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(p.key))`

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

// EnsureMeaningVectorPartitions first takes away the partition of each project whose key no name may hold
// (projectKeyUnnamed), then gives each other project a partition of meaning_vectors, and each partition the row security of
// meaning_vectors: Postgres applies a table's policies only to a statement that names that table.
// A partition that a release before this one made, also beside this one in a rollout, gets it on the next pass, and so
// does each partition after a migration changes the policies of meaning_vectors. The read login holds no right on a
// partition, so naming one before that pass gives it nothing.
func (s *Store) EnsureMeaningVectorPartitions(ctx context.Context) error {
	if err := s.dropHiddenMeaningVectorPartitions(ctx); err != nil {
		return err
	}
	if err := s.attachMissingMeaningVectorPartitions(ctx); err != nil {
		return err
	}
	return s.protectMeaningVectorPartitions(ctx)
}

// dropHiddenMeaningVectorPartitions ends each move that a call of DropMeaningVectorPartition left halfway, and makes each
// that nobody began. A partition that another transaction holds waits for the next pass and holds up no other.
func (s *Store) dropHiddenMeaningVectorPartitions(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `select p.key from public.projects p where `+meaningVectorPartitionMustGo+` order by p.key`)
	if err != nil {
		return fmt.Errorf("list the meaning vector partitions of hidden projects: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the meaning vector partitions of hidden projects: %w", err)
	}
	for _, key := range keys {
		err := s.DropMeaningVectorPartition(ctx, key)
		if err := ctx.Err(); err != nil {
			return err
		}
		switch {
		case err == nil:
		case errors.Is(err, ErrMeaningVectorPartitionsBusy), errors.Is(err, ErrProjectKeyNamed):
			slog.Info("dispatch: meaning vector partition removal stopped; a later pass goes on from there", "project", key, "error", err)
		default:
			slog.Error("dispatch: meaning vector partition removal failed", "project", key, "error", err)
		}
	}
	return nil
}

func (s *Store) attachMissingMeaningVectorPartitions(ctx context.Context) error {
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
	return nil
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
			return protectPartition(ctx, tx, "meaning_vectors", table)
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
	if err := protectPartition(ctx, tx, "meaning_vectors", table); err != nil {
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
