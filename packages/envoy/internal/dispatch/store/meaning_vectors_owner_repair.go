package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const MeaningVectorOwnerRepairBatch = 100

const meaningVectorOwnerRepairWindows = 100

// meaningVectorOwnerRepairStatementBound bounds each statement of an owner's repair, of which two can
// take all of it: the copy and the check that the copy is whole. A pass runs for three of it and
// begins no repair with less than two left, so PostgreSQL ends a slow statement of the first repair
// of a pass before the pass itself ends. A failed repair goes behind the others only while its pass
// still runs, so one that the pass's end cut off would come first in every pass.
const meaningVectorOwnerRepairStatementBound = 5 * time.Second

var meaningVectorOwnerRepairBounds = meaningVectorOwnerRepairBoundsOf(meaningVectorOwnerRepairStatementBound)

func meaningVectorOwnerRepairBoundsOf(statement time.Duration) string {
	return fmt.Sprintf(`set local lock_timeout = '100ms'; set local statement_timeout = '%dms'`, statement.Milliseconds())
}

var ErrMeaningVectorOwnerRepairStatisticsUnavailable = errors.New("meaning vector owner repair transaction statistics unavailable")

func RepairMeaningVectorOwners(ctx context.Context, pool *Pool, limit int) (int, error) {
	return repairMeaningVectorOwnersWithin(ctx, pool, limit, meaningVectorOwnerRepairStatementBound)
}

func repairMeaningVectorOwnersWithin(ctx context.Context, pool *Pool, limit int, statement time.Duration) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	limit = min(limit, MeaningVectorOwnerRepairBatch)
	ctx, cancel := context.WithTimeout(ctx, 3*statement)
	defer cancel()

	if err := observeMeaningVectorOwnerRepairs(ctx, pool, limit); err != nil {
		return 0, err
	}
	var skipped []int64
	repaired := 0
	for repaired+len(skipped) < limit {
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 2*statement {
			break
		}
		done, blockedID, err := repairOneMeaningVectorOwner(ctx, pool, statement, skipped)
		if err != nil {
			return repaired, err
		}
		if blockedID != 0 {
			skipped = append(skipped, blockedID)
			continue
		}
		if !done {
			break
		}
		repaired++
	}
	return repaired, nil
}

func repairOneMeaningVectorOwner(ctx context.Context, pool *Pool, statement time.Duration, skipped []int64) (done bool, blockedID int64, err error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, 0, fmt.Errorf("begin meaning vector owner repair: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBoundsOf(statement)); err != nil {
		return false, 0, fmt.Errorf("bound meaning vector owner repair: %w", err)
	}
	var tracking bool
	if err := tx.QueryRow(ctx, `select current_setting('track_activities') = 'on'`).Scan(&tracking); err != nil {
		return false, 0, fmt.Errorf("read meaning vector repair statistics setting: %w", err)
	}
	if !tracking {
		return false, 0, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return false, 0, fmt.Errorf("clear transaction statistics snapshot: %w", err)
	}
	oldest, oldestPID, err := meaningVectorRepairWaitsFor(ctx, tx)
	if err != nil {
		return false, 0, err
	}
	var preparedGID *string
	if err := tx.QueryRow(ctx, `select (select gid from pg_prepared_xacts where database = current_database() order by prepared, gid limit 1)`).Scan(&preparedGID); err != nil {
		return false, 0, fmt.Errorf("read prepared transactions for meaning vector owner repair: %w", err)
	}
	if preparedGID != nil {
		if err := warnStalledMeaningVectorRepair(ctx, tx, nil, nil, preparedGID); err != nil {
			return false, 0, err
		}
		return false, 0, nil
	}
	var id int64
	var kind, owner string
	var overdue bool
	err = tx.QueryRow(ctx, `select id, kind, owner_id, queued_at < clock_timestamp() - $3::double precision * interval '1 second'
		from public.meaning_vectors_owner_repairs
		where seen_at is not null and ($1::timestamptz is null or seen_at < $1::timestamptz)
		  and id <> all(coalesce($2::bigint[], '{}'::bigint[]))
		order by coalesce(order_at, seen_at), id limit 1 for update skip locked`, oldest, skipped, MeaningVectorRepairStallBound.Seconds()).Scan(&id, &kind, &owner, &overdue)
	if errors.Is(err, pgx.ErrNoRows) {
		if oldest != nil {
			if err := warnStalledMeaningVectorRepair(ctx, tx, oldest, oldestPID, nil); err != nil {
				return false, 0, err
			}
		}
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("claim meaning vector owner repair: %w", err)
	}
	if _, err := tx.Exec(ctx, `select public.meaning_vectors_repair_owner_batch($1, $2, $3)`, kind, owner, meaningVectorOwnerRepairWindows); err != nil {
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return false, id, nil
		}
		return skipFailedMeaningVectorRepair(ctx, pool, tx, id, kind, owner, overdue, err)
	}
	var finished bool
	if err := tx.QueryRow(ctx, `select public.meaning_vectors_owner_copied($1, $2)`, kind, owner).Scan(&finished); err != nil {
		return skipFailedMeaningVectorRepair(ctx, pool, tx, id, kind, owner, overdue, err)
	}
	step := `update public.meaning_vectors_owner_repairs set order_at = clock_timestamp() where id = $1`
	if finished {
		step = `delete from public.meaning_vectors_owner_repairs where id = $1`
	}
	if _, err := tx.Exec(ctx, step, id); err != nil {
		return false, 0, fmt.Errorf("finish meaning vector owner repair %d: %w", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, fmt.Errorf("commit meaning vector owner repair: %w", err)
	}
	return true, 0, nil
}

func meaningVectorRepairWaitsFor(ctx context.Context, tx pgx.Tx) (*time.Time, *int32, error) {
	var oldest *time.Time
	var oldestPID *int32
	var unknown bool
	if err := tx.QueryRow(ctx, `with in_transaction as materialized (
		select distinct pid from pg_locks where locktype = 'virtualxid'
	), maintenance as materialized (
		select pid from pg_stat_progress_vacuum
		union
		select pid from pg_stat_progress_create_index where command in ('CREATE INDEX CONCURRENTLY', 'REINDEX CONCURRENTLY')
	)
	select min(a.xact_start),
	       coalesce(bool_or(a.xact_start is null and a.state is distinct from 'idle' and x.pid is not null), false),
	       (array_agg(a.pid order by a.xact_start, a.pid) filter (where a.xact_start is not null))[1]
	from pg_stat_activity a left join in_transaction x on x.pid = a.pid
	where a.datid = (select oid from pg_database where datname = current_database()) and a.pid <> pg_backend_pid()
	  and a.usesysid = (select oid from pg_roles where rolname = session_user)
	  and not (`+MaintenanceBackend+`)
	  and not exists (select from maintenance m where m.pid = coalesce(a.leader_pid, a.pid))`).Scan(&oldest, &unknown, &oldestPID); err != nil {
		return nil, nil, fmt.Errorf("read open transactions for meaning vector owner repair: %w", err)
	}
	if unknown {
		return nil, nil, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	return oldest, oldestPID, nil
}

// MeaningVectorRepairStallBound is how long after its queueing a repair still queued is warned of:
// the stall warning's bound (warnStalledMeaningVectorRepair), and one a repair that still fails is
// warned of past too (skipFailedMeaningVectorRepair).
const MeaningVectorRepairStallBound = 10 * time.Minute

const meaningVectorRepairFailedLine = "dispatch: a meaning vector owner repair failed; the repairs after it go on, and it stays queued for a later pass"

var meaningVectorRepairFailingLine = fmt.Sprintf("dispatch: a meaning vector owner repair queued over %d minutes ago still fails; its owner's windows stay uncopied, and its project's meaning arms do not find them, until it succeeds",
	int(MeaningVectorRepairStallBound/time.Minute))

func skipFailedMeaningVectorRepair(ctx context.Context, pool *Pool, tx pgx.Tx, id int64, kind, owner string, overdue bool, err error) (bool, int64, error) {
	if ctx.Err() != nil {
		return false, 0, fmt.Errorf("repair meaning vector owner %s/%s: %w", kind, owner, err)
	}
	line, log := meaningVectorRepairFailedLine, slog.Info
	if overdue {
		line, log = meaningVectorRepairFailingLine, slog.Warn
	}
	log(line, "repair", id, "kind", kind, "owner", owner, "error", err)
	if err := tx.Rollback(ctx); err != nil {
		return false, 0, fmt.Errorf("roll back failed meaning vector owner repair %d: %w", id, err)
	}
	if err := moveMeaningVectorRepairBehind(ctx, pool, id); err != nil {
		return false, 0, fmt.Errorf("move failed meaning vector owner repair %d behind the queue: %w", id, err)
	}
	return false, id, nil
}

func moveMeaningVectorRepairBehind(ctx context.Context, pool *Pool, id int64) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update public.meaning_vectors_owner_repairs set order_at = clock_timestamp()
			where id = (select id from public.meaning_vectors_owner_repairs where id = $1 for update skip locked)`, id)
		return err
	})
}

func warnStalledMeaningVectorRepair(ctx context.Context, tx pgx.Tx, oldest *time.Time, pid *int32, preparedGID *string) error {
	var queued *time.Time
	err := tx.QueryRow(ctx, `select min(queued_at) from meaning_vectors_owner_repairs
		where seen_at is not null and queued_at < clock_timestamp() - $3::double precision * interval '1 second'
		  and ($1::boolean or ($2::timestamptz is not null and seen_at > $2::timestamptz))`,
		preparedGID != nil, oldest, MeaningVectorRepairStallBound.Seconds()).Scan(&queued)
	if err != nil {
		return fmt.Errorf("read stalled meaning vector repair: %w", err)
	}
	if queued == nil {
		return nil
	}
	if preparedGID != nil {
		slog.Warn("dispatch: meaning vector owner repair stalled", "queued_at", *queued, "prepared_gid", *preparedGID)
	} else if oldest != nil && pid != nil {
		slog.Warn("dispatch: meaning vector owner repair stalled", "queued_at", *queued, "blocking_pid", *pid, "xact_start", *oldest)
	}
	return nil
}

func observeMeaningVectorOwnerRepairs(ctx context.Context, pool *Pool, limit int) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin meaning vector owner observation: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
		return fmt.Errorf("bound meaning vector owner observation: %w", err)
	}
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
