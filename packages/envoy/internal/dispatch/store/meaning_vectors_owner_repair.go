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

// MeaningVectorOwnerRepairBatch bounds each maintenance pass.
const MeaningVectorOwnerRepairBatch = 100

const meaningVectorOwnerRepairBounds = `set local lock_timeout = '100ms'; set local statement_timeout = '5s'`

// ErrMeaningVectorOwnerRepairStatisticsUnavailable means an open transaction's
// start cannot be read, so the worker must leave the observed repairs queued.
var ErrMeaningVectorOwnerRepairStatisticsUnavailable = errors.New("meaning vector owner repair transaction statistics unavailable")

// RepairMeaningVectorOwners observes committed entries, then repairs at most
// limit entries after older transactions of this login and all prepared
// transactions have drained. The caller holds the maintenance sweep lease.
func RepairMeaningVectorOwners(ctx context.Context, pool *Pool, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	limit = min(limit, MeaningVectorOwnerRepairBatch)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if err := observeRepairs(ctx, pool, meaningVectorOwnerRepairQueue, limit); err != nil {
		return 0, err
	}
	var skipped []int64
	repaired := 0
	for repaired+len(skipped) < limit {
		done, blockedID, err := repairOneMeaningVectorOwner(ctx, pool, skipped)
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

// Each owner has its own short transaction, so its source locks are released
// before the next owner is attempted. A busy owner stays queued for a later pass.
func repairOneMeaningVectorOwner(ctx context.Context, pool *Pool, skipped []int64) (done bool, blockedID int64, err error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, 0, fmt.Errorf("begin meaning vector owner repair: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
		return false, 0, fmt.Errorf("bound meaning vector owner repair: %w", err)
	}
	horizon, err := readRepairHorizon(ctx, tx)
	if err != nil {
		return false, 0, err
	}
	if horizon.preparedGID != nil {
		return false, 0, warnStalledRepair(ctx, tx, meaningVectorOwnerRepairQueue, horizon)
	}
	var id int64
	var kind, owner string
	err = tx.QueryRow(ctx, `select id, kind, owner_id from public.meaning_vectors_owner_repairs
		where seen_at is not null and ($1::timestamptz is null or seen_at < $1::timestamptz)
		  and id <> all(coalesce($2::bigint[], '{}'::bigint[]))
		order by seen_at, id limit 1 for update skip locked`, horizon.oldest, skipped).Scan(&id, &kind, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		if horizon.oldest != nil {
			return false, 0, warnStalledRepair(ctx, tx, meaningVectorOwnerRepairQueue, horizon)
		}
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("claim meaning vector owner repair: %w", err)
	}
	if _, err := tx.Exec(ctx, `select public.meaning_vectors_repair_owner($1, $2)`, kind, owner); err != nil {
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return false, id, nil
		}
		return false, 0, fmt.Errorf("repair meaning vector owner %s/%s: %w", kind, owner, err)
	}
	if _, err := tx.Exec(ctx, `delete from public.meaning_vectors_owner_repairs where id = $1`, id); err != nil {
		return false, 0, fmt.Errorf("delete meaning vector owner repair %d: %w", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, fmt.Errorf("commit meaning vector owner repair: %w", err)
	}
	return true, 0, nil
}

// repairQueue is a queue of repairs a maintenance pass works through once the writers older than
// its sight of each row have ended: its table, and the line that warns of a stalled one.
type repairQueue struct {
	table, stalled string
}

var meaningVectorOwnerRepairQueue = repairQueue{
	table: "public.meaning_vectors_owner_repairs", stalled: "dispatch: meaning vector owner repair stalled",
}

// repairHorizon is what a repair reads of the transactions that could still write a queued row's
// source: the start of the oldest open transaction of this login and its backend, and a prepared
// transaction's gid, where one is held.
type repairHorizon struct {
	oldest      *time.Time
	oldestPID   *int32
	preparedGID *string
}

// readRepairHorizon reads the repairHorizon in tx, answering
// ErrMeaningVectorOwnerRepairStatisticsUnavailable where an open transaction's start cannot be read.
func readRepairHorizon(ctx context.Context, tx pgx.Tx) (repairHorizon, error) {
	var horizon repairHorizon
	var tracking bool
	if err := tx.QueryRow(ctx, `select current_setting('track_activities') = 'on'`).Scan(&tracking); err != nil {
		return horizon, fmt.Errorf("read meaning vector repair statistics setting: %w", err)
	}
	if !tracking {
		return horizon, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return horizon, fmt.Errorf("clear transaction statistics snapshot: %w", err)
	}
	// A same-login backend normally exposes xact_start. If it instead has no
	// readable start but holds a virtual transaction lock, and was not observed
	// idle, its age is unknown; do not treat that as a drained horizon.
	var unknown bool
	if err := tx.QueryRow(ctx, `with in_transaction as materialized (
		select distinct pid from pg_locks where locktype = 'virtualxid'
	)
	select min(a.xact_start),
	       coalesce(bool_or(a.xact_start is null and a.state is distinct from 'idle' and x.pid is not null), false),
	       (array_agg(a.pid order by a.xact_start, a.pid) filter (where a.xact_start is not null))[1]
	from pg_stat_activity a left join in_transaction x on x.pid = a.pid
	where a.datid = (select oid from pg_database where datname = current_database()) and a.pid <> pg_backend_pid()
	  and a.usesysid = (select oid from pg_roles where rolname = session_user)`).Scan(&horizon.oldest, &unknown, &horizon.oldestPID); err != nil {
		return horizon, fmt.Errorf("read open transactions for meaning vector owner repair: %w", err)
	}
	if unknown {
		return horizon, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	// Read this after activity: a transaction seen active above can prepare
	// before this statement. Blocking every prepared transaction closes that gap.
	if err := tx.QueryRow(ctx, `select (select gid from pg_prepared_xacts where database = current_database() order by prepared, gid limit 1)`).Scan(&horizon.preparedGID); err != nil {
		return horizon, fmt.Errorf("read prepared transactions for meaning vector owner repair: %w", err)
	}
	return horizon, nil
}

func warnStalledRepair(ctx context.Context, tx pgx.Tx, queue repairQueue, horizon repairHorizon) error {
	var queued *time.Time
	err := tx.QueryRow(ctx, `select min(queued_at) from `+queue.table+`
		where seen_at is not null and queued_at < clock_timestamp() - interval '10 minutes'
		  and ($1::boolean or ($2::timestamptz is not null and seen_at > $2::timestamptz))`,
		horizon.preparedGID != nil, horizon.oldest).Scan(&queued)
	if err != nil {
		return fmt.Errorf("read stalled repair of %s: %w", queue.table, err)
	}
	if queued == nil {
		return nil
	}
	if horizon.preparedGID != nil {
		slog.Warn(queue.stalled, "queued_at", *queued, "prepared_gid", *horizon.preparedGID)
	} else if horizon.oldest != nil && horizon.oldestPID != nil {
		slog.Warn(queue.stalled, "queued_at", *queued, "blocking_pid", *horizon.oldestPID, "xact_start", *horizon.oldest)
	}
	return nil
}

// observeRepairs stamps seen_at on at most limit rows of queue that no pass has seen yet.
func observeRepairs(ctx context.Context, pool *Pool, queue repairQueue, limit int) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin the observation of %s: %w", queue.table, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
		return fmt.Errorf("bound the observation of %s: %w", queue.table, err)
	}
	// queued_at can predate the enqueue commit. Stamp only rows visible to this
	// transaction and commit the stamp before examining transaction starts.
	if _, err := tx.Exec(ctx, `with batch as (
		select id from `+queue.table+` where seen_at is null
		order by id limit $1 for update skip locked
	) update `+queue.table+` q set seen_at = clock_timestamp()
	from batch where q.id = batch.id`, limit); err != nil {
		return fmt.Errorf("observe %s: %w", queue.table, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the observation of %s: %w", queue.table, err)
	}
	return nil
}
