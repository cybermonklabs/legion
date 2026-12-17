package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// MeaningVectorOwnerRepairBatch bounds each maintenance pass.
const MeaningVectorOwnerRepairBatch = 100

// meaningVectorOwnerRepairWindows is how many of an owner's windows one repair call copies at most
// (meaning_vectors_repair_owner_batch): 100 inserts into INFRA's graph took 1.75 to 1.82 s on a
// dedicated bed, under meaningVectorOwnerRepairStatementBound.
const meaningVectorOwnerRepairWindows = 100

// meaningVectorOwnerRepairStatementBound is the statement bound of each repair step
// (meaningVectorOwnerRepairBounds).
const meaningVectorOwnerRepairStatementBound = 5 * time.Second

var meaningVectorOwnerRepairBounds = fmt.Sprintf(`set local lock_timeout = '100ms'; set local statement_timeout = '%dms'`,
	meaningVectorOwnerRepairStatementBound.Milliseconds())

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

	if err := observeMeaningVectorOwnerRepairs(ctx, pool, limit); err != nil {
		return 0, err
	}
	var skipped []int64
	repaired := 0
	for repaired+len(skipped) < limit {
		// A step runs one statement of up to its 5-second bound, so none starts that the pass's
		// own deadline would cut off; the queue keeps what is left for the next pass.
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < meaningVectorOwnerRepairStatementBound {
			break
		}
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
	// Read this after activity: a transaction seen active above can prepare
	// before this statement. Blocking every prepared transaction closes that gap.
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
	// The gate reads seen_at, the repair's first observation; the queue's order is order_at, which a
	// batch that leaves windows to copy moves forward, else seen_at.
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
	// A call copies at most meaningVectorOwnerRepairWindows of the owner's windows
	// (meaning_vectors_repair_owner_batch, migration 20261215200438); the row stays queued until the
	// owner's partition holds them all (meaning_vectors_owner_copied), so a large owner's repair goes
	// on in later transactions, each within the statement bound. The call also deletes every copy of
	// the owner that no longer belongs where it stands, so the row is swept after its first call: a
	// partition the owner left waits for that call alone (swept_at), not for the copies into the
	// owner's new partition. A call that leaves windows to copy also moves the row behind the queue
	// (order_at), so the next claim takes the repairs queued after it before its next batch: one
	// large owner does not take every pass's budget until it is done. seen_at keeps the first
	// observation, so the gate and the stall warning still date the repair from then.
	if _, err := tx.Exec(ctx, `select public.meaning_vectors_repair_owner_batch($1, $2, $3)`, kind, owner, meaningVectorOwnerRepairWindows); err != nil {
		if isLockNotAvailable(err) {
			return false, id, nil
		}
		return skipFailedMeaningVectorRepair(ctx, id, kind, owner, overdue, err)
	}
	var finished bool
	if err := tx.QueryRow(ctx, `select public.meaning_vectors_owner_copied($1, $2)`, kind, owner).Scan(&finished); err != nil {
		return skipFailedMeaningVectorRepair(ctx, id, kind, owner, overdue, err)
	}
	step := `update public.meaning_vectors_owner_repairs set swept_at = coalesce(swept_at, clock_timestamp()), order_at = clock_timestamp() where id = $1`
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

// meaningVectorRepairWaitsFor answers the oldest transaction start of another backend of this
// login in this database that a repair must wait for, and that backend's pid, both nil where none
// is open, read on tx after its statistics snapshot is cleared.
//
// A same-login backend normally exposes xact_start. If it instead has no readable start but holds a
// virtual transaction lock, and was not observed idle, its age is unknown, and the answer is
// ErrMeaningVectorOwnerRepairStatisticsUnavailable rather than a drained horizon.
//
// Two kinds of backend are left out, since neither writes an embeddings row or a copy, so no copy a
// repair makes can race one of theirs, and each can run for minutes to hours, which would hold
// every repair observed after it began for as long; the stall warning names none of them either:
//   - a maintenance backend, whose application_name begins with MaintenanceApplicationPrefix: the
//     freeze's VACUUM, the index upkeep's rebuilds and cleanups, a server-side index build, a
//     leftover's drop, and the prewarm pass's own transactions (MeaningVectorPassApplicationName);
//   - a backend running a command PostgreSQL refuses inside a transaction block, found by what it
//     runs, with its parallel workers (leader_pid): a VACUUM (pg_stat_progress_vacuum), and a
//     CREATE INDEX CONCURRENTLY or REINDEX CONCURRENTLY (pg_stat_progress_create_index), whoever
//     runs it. A plain CREATE INDEX or REINDEX is counted: it can run in a transaction that wrote
//     rows. A command still waiting for its table's lock has not begun its progress report, so it
//     is counted while it waits.
//
// A login reads the command of its own backends in these views as it reads their xact_start, and
// one statistics snapshot gives pg_stat_activity and the progress views the same copy of each
// backend.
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
	  and not starts_with(a.application_name, $1)
	  and not exists (select from maintenance m where m.pid = coalesce(a.leader_pid, a.pid))`, MaintenanceApplicationPrefix).Scan(&oldest, &unknown, &oldestPID); err != nil {
		return nil, nil, fmt.Errorf("read open transactions for meaning vector owner repair: %w", err)
	}
	if unknown {
		return nil, nil, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	return oldest, oldestPID, nil
}

// MeaningVectorRepairStallBound is how long after its queueing a repair still queued is warned of:
// the stall warning's bound (warnStalledMeaningVectorRepair), one a repair that still fails is
// warned of past too (skipFailedMeaningVectorRepair), and the one past which the prewarm pass warns
// of a partition still held.
const MeaningVectorRepairStallBound = 10 * time.Minute

const meaningVectorRepairFailedLine = "dispatch: a meaning vector owner repair failed; the repairs after it go on, and it stays queued for a later pass"

var meaningVectorRepairFailingLine = fmt.Sprintf("dispatch: a meaning vector owner repair queued over %d minutes ago still fails; a partition whose dirty rows wait on it stays out of search until it succeeds",
	int(MeaningVectorRepairStallBound/time.Minute))

// skipFailedMeaningVectorRepair is repairOneMeaningVectorOwner's answer for a repair whose own work
// failed with an error other than 55P03, such as 57014 from its statement bound: the repair stays
// queued and is skipped for the rest of the pass, as a busy one is, so it does not hold the repairs
// behind it, and the failure is logged, as a warning once the repair was queued longer than
// MeaningVectorRepairStallBound ago. A failure the pass's own deadline or cancellation caused
// ends the pass instead.
func skipFailedMeaningVectorRepair(ctx context.Context, id int64, kind, owner string, overdue bool, err error) (bool, int64, error) {
	if ctx.Err() != nil {
		return false, 0, fmt.Errorf("repair meaning vector owner %s/%s: %w", kind, owner, err)
	}
	line, log := meaningVectorRepairFailedLine, slog.Info
	if overdue {
		line, log = meaningVectorRepairFailingLine, slog.Warn
	}
	log(line, "repair", id, "kind", kind, "owner", owner, "error", err)
	return false, id, nil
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
