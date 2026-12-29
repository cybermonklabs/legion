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

// EnsureMeaningVectorPartitions first takes away the partition of each project that is private or whose privacy
// preparation stands, since every database login can read the names, bounds and constraints of all tables and those of
// a partition hold its project's key. Then it gives each other project a partition of meaning_vectors. While a
// partition is taken away, a reader of meaning_vectors finds only the vectors of the project that have moved already.
func (s *Store) EnsureMeaningVectorPartitions(ctx context.Context) error {
	if err := s.dropHiddenMeaningVectorPartitions(ctx); err != nil {
		return err
	}
	return s.attachMissingMeaningVectorPartitions(ctx)
}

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
		err := s.dropMeaningVectorPartition(ctx, key, dropMeaningVectorPartitionStep)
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
	rows, err := s.Pool.Query(ctx, `select p.key, public.meaning_vectors_partition_name(p.key), `+meaningVectorPartitionStands+`
		from public.projects p
		where not `+meaningVectorProjectHasPartition+` and not `+projectKeyUnnamed+`
		order by p.key`)
	if err != nil {
		return fmt.Errorf("list missing meaning vector partitions: %w", err)
	}
	type project struct {
		key, table string
		detached   bool
	}
	var missing []project
	for rows.Next() {
		var p project
		if err := rows.Scan(&p.key, &p.table, &p.detached); err != nil {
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
		var err error
		if p.detached {
			err = s.dropMeaningVectorPartition(ctx, p.key, finishMeaningVectorDropStep)
		}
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
	return ctx.Err()
}

func (s *Store) attachMeaningVectorPartition(ctx context.Context, key, table string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		return attachMeaningVectorPartitionInTx(ctx, tx, key, table)
	})
}

func attachMeaningVectorPartitionInTx(ctx context.Context, tx pgx.Tx, key, table string) error {
	if _, err := tx.Exec(ctx, `set local lock_timeout='500ms'`); err != nil {
		return err
	}
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, meaningVectorsPartitionAttachLockKey).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return nil
	}
	var attached, unnamed bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from pg_inherits h join pg_class c on c.oid=h.inhrelid
		join pg_namespace n on n.oid=c.relnamespace where h.inhparent='public.meaning_vectors'::regclass
		and n.nspname='public' and c.relname=$1),
		coalesce((select `+projectKeyUnnamed+` from public.projects p where p.key=$2), true)`, table, key).Scan(&attached, &unnamed); err != nil {
		return err
	}
	if attached || unnamed {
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
