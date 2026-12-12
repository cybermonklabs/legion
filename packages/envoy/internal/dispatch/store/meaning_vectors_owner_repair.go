package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const meaningVectorOwnerRepairMaxBatch = 200

// ErrMeaningVectorOwnerRepairStatisticsUnavailable means an open transaction's
// start cannot be read, so the worker must leave the observed repairs queued.
var ErrMeaningVectorOwnerRepairStatisticsUnavailable = errors.New("meaning vector owner repair transaction statistics unavailable")

// RepairMeaningVectorOwners observes committed entries, then repairs at most
// limit entries after older transactions of this login and all prepared
// transactions have drained. The caller holds the shared-pool worker lease.
func (s *Store) RepairMeaningVectorOwners(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	limit = min(limit, meaningVectorOwnerRepairMaxBatch)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if err := s.observeMeaningVectorOwnerRepairs(ctx, limit); err != nil {
		return 0, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("begin meaning vector owner repair: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local lock_timeout = '250ms'; set local statement_timeout = '5s'`); err != nil {
		return 0, fmt.Errorf("bound meaning vector owner repair: %w", err)
	}
	var tracking bool
	if err := tx.QueryRow(ctx, `select current_setting('track_activities') = 'on'`).Scan(&tracking); err != nil {
		return 0, fmt.Errorf("read meaning vector repair statistics setting: %w", err)
	}
	if !tracking {
		return 0, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return 0, fmt.Errorf("clear transaction statistics snapshot: %w", err)
	}
	// A same-login backend normally exposes xact_start. If it instead has no
	// readable start but holds a virtual transaction lock, and was not observed
	// idle, its age is unknown; do not treat that as a drained horizon.
	var oldest *time.Time
	var unknown bool
	if err := tx.QueryRow(ctx, `with in_transaction as materialized (
		select distinct pid from pg_locks where locktype = 'virtualxid'
	)
	select min(a.xact_start),
	       coalesce(bool_or(a.xact_start is null and a.state is distinct from 'idle' and x.pid is not null), false)
	from pg_stat_activity a left join in_transaction x on x.pid = a.pid
	where a.datid = (select oid from pg_database where datname = current_database()) and a.pid <> pg_backend_pid()
	  and a.usesysid = (select oid from pg_roles where rolname = session_user)`).Scan(&oldest, &unknown); err != nil {
		return 0, fmt.Errorf("read open transactions for meaning vector owner repair: %w", err)
	}
	if unknown {
		return 0, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	// Read this after activity: a transaction seen active above can prepare
	// before this statement. Blocking every prepared transaction closes that gap.
	var prepared bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from pg_prepared_xacts where database = current_database())`).Scan(&prepared); err != nil {
		return 0, fmt.Errorf("read prepared transactions for meaning vector owner repair: %w", err)
	}
	if prepared {
		return 0, nil
	}

	rows, err := tx.Query(ctx, `select id, kind, owner_id from public.meaning_vectors_owner_repairs
		where seen_at is not null and ($2::timestamptz is null or seen_at < $2::timestamptz)
		order by seen_at, id limit $1 for update skip locked`, limit, oldest)
	if err != nil {
		return 0, fmt.Errorf("claim meaning vector owner repairs: %w", err)
	}
	type repair struct {
		id          int64
		kind, owner string
	}
	var repairs []repair
	for rows.Next() {
		var r repair
		if err := rows.Scan(&r.id, &r.kind, &r.owner); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read meaning vector owner repair: %w", err)
		}
		repairs = append(repairs, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, fmt.Errorf("read meaning vector owner repairs: %w", err)
	}
	for _, r := range repairs {
		if _, err := tx.Exec(ctx, `select public.meaning_vectors_sync_owner($1, $2)`, r.kind, r.owner); err != nil {
			return 0, fmt.Errorf("sync meaning vector owner %s/%s: %w", r.kind, r.owner, err)
		}
		if _, err := tx.Exec(ctx, `delete from public.meaning_vectors_owner_repairs where id = $1`, r.id); err != nil {
			return 0, fmt.Errorf("delete meaning vector owner repair %d: %w", r.id, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit meaning vector owner repairs: %w", err)
	}
	return len(repairs), nil
}

func (s *Store) observeMeaningVectorOwnerRepairs(ctx context.Context, limit int) error {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin meaning vector owner observation: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local lock_timeout = '250ms'; set local statement_timeout = '5s'`); err != nil {
		return fmt.Errorf("bound meaning vector owner observation: %w", err)
	}
	// queued_at can predate the enqueue commit. Stamp only rows visible to this
	// transaction and commit the stamp before examining transaction starts.
	if _, err := tx.Exec(ctx, `with batch as (
		select id from public.meaning_vectors_owner_repairs where seen_at is null
		order by id limit $1 for update skip locked
	) update public.meaning_vectors_owner_repairs q set seen_at = clock_timestamp()
	from batch where q.id = batch.id`, limit); err != nil {
		return fmt.Errorf("observe meaning vector owner repairs: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit meaning vector owner observation: %w", err)
	}
	return nil
}
