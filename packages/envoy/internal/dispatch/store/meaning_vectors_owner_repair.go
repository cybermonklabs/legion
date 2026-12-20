package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// MeaningVectorOwnerRepairBatch bounds each maintenance pass.
const MeaningVectorOwnerRepairBatch = 100

// DefaultMeaningVectorOwnerRepairCopies is how many copies one batch of an owner repair walks, and
// MaxMeaningVectorOwnerRepairCopies the most DISPATCH_MEANING_REPAIR_BATCH may set: one, as a
// statement of the embedding queue writes one row holding a vector, since a written copy is an
// insert into its partition's HNSW graph, which pgvector does not interrupt, and one into a cold
// graph was measured at up to 1.9 s, about 2,766 pages at 0.687 ms a page, of the about 4,900 a
// batch may read cold within its 3.5 s statement bound.
const (
	DefaultMeaningVectorOwnerRepairCopies = 1
	MaxMeaningVectorOwnerRepairCopies     = 1
)

// meaningVectorOwnerRepairBounds bounds the transactions that observe and pick the queued owners:
// each lock is a try, and the owner stays queued for the next pass instead.
const meaningVectorOwnerRepairBounds = `set local lock_timeout = '1ms'; set local statement_timeout = '5s'`

// meaningVectorOwnerRepairBatchBounds bounds each batch of a repair, a transaction of its own, under
// the 5 s every transaction of the server keeps: transaction_timeout ends the whole transaction's
// work on the server at 4.5 s, set to 0 first because PostgreSQL leaves running the timer a session
// default armed at the begin when a positive value replaces it, and arms one anew only from 0;
// statement_timeout ends each statement at 3.5 s, before it; and each lock is a try, so a relation
// an attach or a migration holds, or a row a writer outside Dispatch wrote, leaves the owner queued
// at the batch the repair reached.
const meaningVectorOwnerRepairBatchBounds = `set local transaction_timeout = 0; set local transaction_timeout = '4500ms'; set local statement_timeout = '3500ms'; set local lock_timeout = '1ms'`

// meaningVectorOwnerPartitionBounds bounds the read of a repair's owner's project and the record
// of an entry that awaits its partition (meaningVectorOwnerPartition): each lock is a try.
const meaningVectorOwnerPartitionBounds = `select set_config('lock_timeout', '1ms', true), set_config('statement_timeout', '5000', true)`

// meaningVectorOwnerRepairTakeable is the condition on a queue entry that the repair may take it:
// it waits for no partition, or the project it waits for has its partition attached (migration
// 20261216010614).
const meaningVectorOwnerRepairTakeable = `(awaiting_partition is null or public.meaning_vectors_partition_attached(awaiting_partition))`

// The lines an owner repair writes: meaningVectorOwnerRepairProgress at INFO for each committed
// batch, with the owner, its project, the phase, the batch size, the ids it walked and what it
// changed; meaningVectorOwnerRepairAwaitingPartition at INFO for an owner whose project has no
// partition of its own attached, with the owner and the project, whose entry the repair leaves
// queued until the partition is attached; and meaningVectorOwnerRepairPassedBound at WARN for a
// batch PostgreSQL ended at one of its bounds (meaningVectorOwnerRepairBatchBounds, or an
// idle_in_transaction_session_timeout a role sets, which the batch does not set), with the owner,
// its project, the phase, the SQLSTATE that ended it (code) and the error, whose entry stays where
// its last committed batch left it.
const (
	meaningVectorOwnerRepairProgress          = "dispatch: meaning vector owner repair batch committed"
	meaningVectorOwnerRepairAwaitingPartition = "dispatch: meaning vector owner repair waits for its project's partition"
	meaningVectorOwnerRepairPassedBound       = "dispatch: a meaning vector owner repair batch passed its bound and rolled back"
)

// ErrMeaningVectorOwnerRepairStatisticsUnavailable means an open transaction's
// start cannot be read, so the worker must leave the observed repairs queued.
var ErrMeaningVectorOwnerRepairStatisticsUnavailable = errors.New("meaning vector owner repair transaction statistics unavailable")

// meaningVectorOwnerUnreadableStartWait is how long the pick (nextMeaningVectorOwnerRepair) reads
// the open transactions again, every meaningVectorOwnerUnreadableStartPoll, while one of this
// login's backends holds a virtual transaction lock and shows no start, before it answers
// ErrMeaningVectorOwnerRepairStatisticsUnavailable. The read takes the backends' statuses and
// pg_locks at two moments of one statement, so a backend whose transaction begins or ends between
// them shows a lock and no start: the backends of a pipelined batch (begin, a lock_timeout, an
// owner lock, commit), whose transactions follow each other closely, did so in the passes beside
// two builds' processes. A start that stays unreadable, a backend's that turned track_activities
// off, still leaves the observed repairs queued. A second of reads keeps the pick's transaction
// within the 5 s every transaction of the server keeps.
const (
	meaningVectorOwnerUnreadableStartWait = time.Second
	meaningVectorOwnerUnreadableStartPoll = 20 * time.Millisecond
)

// RepairMeaningVectorOwners observes committed entries, then repairs at most limit entries after
// older transactions of this login and all prepared transactions have drained, each in batches of
// copies copies (repairOneMeaningVectorOwner). The caller holds the maintenance sweep lease.
func RepairMeaningVectorOwners(ctx context.Context, pool *Pool, limit, copies int) (int, error) {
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
		done, blockedID, err := repairOneMeaningVectorOwner(ctx, pool, skipped, copies)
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

// meaningVectorOwnerRepair is a queued owner repair, with the phase and the last id its last
// committed batch reached, empty before its first.
type meaningVectorOwnerRepair struct {
	id                        int64
	kind, owner, phase, after string
}

// repairOneMeaningVectorOwner repairs the next eligible owner (nextMeaningVectorOwnerRepair). On a
// connection it holds, before any transaction, it tries the owner's key exclusively at session
// level: a writer, the fill or another repair holds it, so it leaves the owner queued, logs
// MeaningVectorOwnerBusy and answers its id as blocked. Holding the key, it reads the owner's
// project (meaningVectorOwnerPartition) and runs the repair's batches on that connection
// (repairMeaningVectorOwnerBatches). For a project with no partition of its own it runs the delete
// phase alone, which takes the owner's stale copies out of the other projects' partitions, then
// leaves the entry queued awaiting that partition, logs meaningVectorOwnerRepairAwaitingPartition
// and answers its id as blocked. It gives the key and the connection back on every path
// (duty.FreeSessionLock).
func repairOneMeaningVectorOwner(ctx context.Context, pool *Pool, skipped []int64, copies int) (done bool, blockedID int64, err error) {
	repair, found, err := nextMeaningVectorOwnerRepair(ctx, pool, skipped)
	if err != nil || !found {
		return false, 0, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("acquire a connection to repair meaning vector owner %s/%s: %w", repair.kind, repair.owner, err)
	}
	key := meaningVectorOwnerHash(`$1::text`, `$2::text`)
	var held bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(`+key+`)`, repair.kind, repair.owner).Scan(&held); err != nil {
		freeMeaningVectorOwnerKey(conn, key, repair)
		return false, 0, fmt.Errorf("try meaning vector owner %s/%s: %w", repair.kind, repair.owner, err)
	}
	if !held {
		conn.Release()
		slog.Info(MeaningVectorOwnerBusy, "site", "repair", "owner", repair.kind+"/"+repair.owner)
		return false, repair.id, nil
	}
	defer freeMeaningVectorOwnerKey(conn, key, repair)
	project, attached, err := meaningVectorOwnerPartition(ctx, conn, repair)
	if IsLockNotAvailable(err) {
		slog.Info(MeaningVectorOwnerBusy, "site", "repair", "owner", repair.kind+"/"+repair.owner, "error", err)
		return false, repair.id, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("read the project of meaning vector owner %s/%s: %w", repair.kind, repair.owner, err)
	}
	busy, awaiting, err := repairMeaningVectorOwnerBatches(ctx, conn, repair, project, attached, copies)
	switch {
	case err != nil:
		return false, 0, err
	case awaiting:
		slog.Info(meaningVectorOwnerRepairAwaitingPartition, "owner", repair.kind+"/"+repair.owner, "project", project)
		return false, repair.id, nil
	case busy:
		return false, repair.id, nil
	}
	return true, 0, nil
}

// meaningVectorOwnerPartition answers the project of repair's owner, empty where the owner is gone,
// and whether that project has a partition of its own attached (meaning_vectors_partition_attached,
// migration 20261216010614); one gone has none to wait for. For a project with none it records the
// project on the entry (awaiting_partition), so that no pass takes the entry again before the
// partition is attached. It is one statement, a transaction of its own on conn whose first round
// trip sets meaningVectorOwnerPartitionBounds, in force when the statement is parsed (BeginTry): an
// entry another transaction holds, or a table a migration holds, answers 55P03.
func meaningVectorOwnerPartition(ctx context.Context, conn *pgxpool.Conn, repair meaningVectorOwnerRepair) (project string, attached bool, err error) {
	tx, err := BeginTry(ctx, conn, "", meaningVectorOwnerPartitionBounds)
	if err != nil {
		return "", false, err
	}
	err = conn.QueryRow(ctx, `with owner as (
		select o.project_key, public.meaning_vectors_partition_attached(o.project_key) as attached
		  from public.meaning_vectors_owner($2::text, case when $2::text = 'issue' then $3::text else $3::text || '#' end) o
		 limit 1
	), awaiting as (
		update public.meaning_vectors_owner_repairs q set awaiting_partition = owner.project_key
		  from owner where q.id = $1 and not owner.attached
		returning q.id
	)
	select coalesce((select project_key from owner), ''), coalesce((select attached from owner), true)`, repair.id, repair.kind, repair.owner).Scan(&project, &attached)
	if err := EndTry(ctx, tx, true, err); err != nil {
		return "", false, err
	}
	return project, attached, nil
}

// freeMeaningVectorOwnerKey gives back the repair's hold of its owner's key and conn: a hold the
// unlock cannot account for closes conn, which ends the session and its locks.
func freeMeaningVectorOwnerKey(conn *pgxpool.Conn, key string, repair meaningVectorOwnerRepair) {
	if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock(`+key+`)`, repair.kind, repair.owner); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
		slog.Warn("dispatch: give back a meaning vector owner repair's key", "owner", repair.kind+"/"+repair.owner, "error", err)
	}
}

// repairMeaningVectorOwnerBatches runs the batches of repair on conn, whose session holds the
// owner's key, from where its last committed batch left it: the 'delete' phase, then, where
// attached, the owner's project having a partition of its own, the 'insert' phase
// (meaning_vectors_repair_owner_batch); where not, it answers awaiting once the 'delete' phase is
// done. Each batch of copies ids is a transaction of its own under
// meaningVectorOwnerRepairBatchBounds that also records how far it reached in the queue entry, or,
// the last, deletes the entry. Each committed batch logs meaningVectorOwnerRepairProgress, with
// project, the owner's project. A batch refused a lock, or ended at one of its bounds, leaves the
// entry where its last committed batch left it, logs MeaningVectorOwnerBusy or
// meaningVectorOwnerRepairPassedBound, and answers busy.
func repairMeaningVectorOwnerBatches(ctx context.Context, conn *pgxpool.Conn, repair meaningVectorOwnerRepair, project string, attached bool, copies int) (busy, awaiting bool, err error) {
	phase, after := repair.phase, repair.after
	if phase == "" {
		phase = "delete"
	}
	for {
		if phase == "insert" && !attached {
			return false, true, nil
		}
		started := time.Now()
		last, changed, err := repairMeaningVectorOwnerBatch(ctx, conn, repair.id, repair.kind, repair.owner, phase, after, copies)
		var pgErr *pgconn.PgError
		switch {
		case IsLockNotAvailable(err):
			slog.Info(MeaningVectorOwnerBusy, "site", "repair", "owner", repair.kind+"/"+repair.owner, "phase", phase, "error", err)
			return true, false, nil
		case ctx.Err() == nil && errors.As(err, &pgErr) && slices.Contains([]string{"57014", "25P04", "25P03"}, pgErr.Code):
			slog.Warn(meaningVectorOwnerRepairPassedBound, "owner", repair.kind+"/"+repair.owner, "project", project, "phase", phase,
				"code", pgErr.Code, "error", err)
			return true, false, nil
		case err != nil:
			return false, false, fmt.Errorf("repair meaning vector owner %s/%s, %s phase after %q: %w", repair.kind, repair.owner, phase, after, err)
		}
		slog.Info(meaningVectorOwnerRepairProgress, "owner", repair.kind+"/"+repair.owner, "project", project, "phase", phase, "batch", copies,
			"after", after, "through", last, "changed", changed, "duration", time.Since(started))
		switch {
		case last != "":
			after = last
		case phase == "delete":
			phase, after = "insert", ""
		default:
			return false, false, nil
		}
	}
}

// repairMeaningVectorOwnerBatch runs one batch of the repair of queue entry id in a transaction of
// its own on conn, and in it records the next batch's start in the entry: the phase and the last
// id the batch walked, the 'insert' phase from its start once the 'delete' phase walked nothing,
// or, once the 'insert' phase walked nothing, the entry deleted. It answers the last id walked,
// empty for none, and how many copies it deleted or wrote.
func repairMeaningVectorOwnerBatch(ctx context.Context, conn *pgxpool.Conn, id int64, kind, owner, phase, after string, copies int) (last string, changed int64, err error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return "", 0, err
	}
	defer func() {
		rollback, cancel := duty.LeaseCall()
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBatchBounds); err != nil {
		return "", 0, err
	}
	var walked *string
	if err := tx.QueryRow(ctx, `select last_id, changed from public.meaning_vectors_repair_owner_batch($1, $2, $3, nullif($4, ''), $5)`,
		kind, owner, phase, after, copies).Scan(&walked, &changed); err != nil {
		return "", 0, err
	}
	switch {
	case walked != nil:
		last = *walked
		_, err = tx.Exec(ctx, `update public.meaning_vectors_owner_repairs set repair_phase = $2, repair_after = $3 where id = $1`, id, phase, last)
	case phase == "delete":
		_, err = tx.Exec(ctx, `update public.meaning_vectors_owner_repairs set repair_phase = 'insert', repair_after = null where id = $1`, id)
	default:
		_, err = tx.Exec(ctx, `delete from public.meaning_vectors_owner_repairs where id = $1`, id)
	}
	if err != nil {
		return "", 0, err
	}
	return last, changed, tx.Commit(ctx)
}

// nextMeaningVectorOwnerRepair picks, in a transaction of its own that writes nothing, the oldest
// observed entry not in skipped once every transaction of this login older than its observation
// and every prepared transaction has ended, warning where one keeps it waiting
// (warnStalledMeaningVectorRepair). It skips an entry another transaction holds: a repair of a
// build before 20261215130306 holds its entry for its whole transaction. It skips an entry that
// waits for a partition not yet attached (meaningVectorOwnerRepairTakeable).
func nextMeaningVectorOwnerRepair(ctx context.Context, pool *Pool, skipped []int64) (repair meaningVectorOwnerRepair, found bool, err error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return repair, false, fmt.Errorf("begin meaning vector owner repair: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
		return repair, false, fmt.Errorf("bound meaning vector owner repair: %w", err)
	}
	var tracking bool
	if err := tx.QueryRow(ctx, `select current_setting('track_activities') = 'on'`).Scan(&tracking); err != nil {
		return repair, false, fmt.Errorf("read meaning vector repair statistics setting: %w", err)
	}
	if !tracking {
		return repair, false, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	// A same-login backend normally exposes xact_start. If it instead has no
	// readable start but holds a virtual transaction lock, and was not observed
	// idle, its age is unknown; do not treat that as a drained horizon until a
	// read finds none (meaningVectorOwnerUnreadableStartWait).
	var oldest *time.Time
	var oldestPID *int32
	unreadableUntil := time.Now().Add(meaningVectorOwnerUnreadableStartWait)
	for {
		if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
			return repair, false, fmt.Errorf("clear transaction statistics snapshot: %w", err)
		}
		var unknown bool
		if err := tx.QueryRow(ctx, `with in_transaction as materialized (
			select distinct pid from pg_locks where locktype = 'virtualxid'
		)
		select min(a.xact_start),
		       coalesce(bool_or(a.xact_start is null and a.state is distinct from 'idle' and x.pid is not null), false),
		       (array_agg(a.pid order by a.xact_start, a.pid) filter (where a.xact_start is not null))[1]
		from pg_stat_activity a left join in_transaction x on x.pid = a.pid
		where a.datid = (select oid from pg_database where datname = current_database()) and a.pid <> pg_backend_pid()
		  and a.usesysid = (select oid from pg_roles where rolname = session_user)`).Scan(&oldest, &unknown, &oldestPID); err != nil {
			return repair, false, fmt.Errorf("read open transactions for meaning vector owner repair: %w", err)
		}
		if !unknown {
			break
		}
		if !time.Now().Before(unreadableUntil) {
			return repair, false, ErrMeaningVectorOwnerRepairStatisticsUnavailable
		}
		select {
		case <-ctx.Done():
			return repair, false, ctx.Err()
		case <-time.After(meaningVectorOwnerUnreadableStartPoll):
		}
	}
	// Read this after activity: a transaction seen active above can prepare
	// before this statement. Blocking every prepared transaction closes that gap.
	var preparedGID *string
	if err := tx.QueryRow(ctx, `select (select gid from pg_prepared_xacts where database = current_database() order by prepared, gid limit 1)`).Scan(&preparedGID); err != nil {
		return repair, false, fmt.Errorf("read prepared transactions for meaning vector owner repair: %w", err)
	}
	if preparedGID != nil {
		return repair, false, warnStalledMeaningVectorRepair(ctx, tx, nil, nil, preparedGID)
	}
	var phase, after *string
	err = tx.QueryRow(ctx, `select id, kind, owner_id, repair_phase, repair_after from public.meaning_vectors_owner_repairs
		where seen_at is not null and ($1::timestamptz is null or seen_at < $1::timestamptz)
		  and id <> all(coalesce($2::bigint[], '{}'::bigint[])) and `+meaningVectorOwnerRepairTakeable+`
		order by seen_at, id limit 1 for update skip locked`, oldest, skipped).Scan(&repair.id, &repair.kind, &repair.owner, &phase, &after)
	if errors.Is(err, pgx.ErrNoRows) {
		if oldest != nil {
			return repair, false, warnStalledMeaningVectorRepair(ctx, tx, oldest, oldestPID, nil)
		}
		return repair, false, nil
	}
	if err != nil {
		return repair, false, fmt.Errorf("claim meaning vector owner repair: %w", err)
	}
	if phase != nil {
		repair.phase = *phase
	}
	if after != nil {
		repair.after = *after
	}
	return repair, true, nil
}

func warnStalledMeaningVectorRepair(ctx context.Context, tx pgx.Tx, oldest *time.Time, pid *int32, preparedGID *string) error {
	var queued *time.Time
	err := tx.QueryRow(ctx, `select min(queued_at) from meaning_vectors_owner_repairs
		where seen_at is not null and queued_at < clock_timestamp() - interval '10 minutes' and `+meaningVectorOwnerRepairTakeable+`
		  and ($1::boolean or ($2::timestamptz is not null and seen_at > $2::timestamptz))`,
		preparedGID != nil, oldest).Scan(&queued)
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
