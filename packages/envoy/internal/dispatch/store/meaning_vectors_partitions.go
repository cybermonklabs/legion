package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const meaningVectorsPartitionAttachLockKey int64 = 0x4d56454350415254

// The bounds of a partition attach's transaction (attachMeaningVectorPartitionInTx), which holds the
// meaning vectors' default partition ACCESS EXCLUSIVE from its lock to its end, the lock ATTACH
// PARTITION takes to scan it. meaningVectorsAttachTransactionBound, its transaction_timeout, ends
// the whole transaction's work on the server at 4.5 s, within the 5 s every transaction of the
// server keeps, and meaningVectorsAttachIdleBound, its idle_in_transaction_session_timeout, ends it
// sooner where the client stops between two statements; neither ends a commit whose flush the
// storage holds, which no timeout ends. Inside them each of its six statements before the move of
// the project's rows out of the default partition runs under meaningVectorsAttachStepBound, and the
// move and ATTACH PARTITION, which scans the default partition for rows of the project, each under
// meaningVectorsAttachMoveBound: 4.4 s in all, so a slow statement ends at its own bound before the
// transaction's.
const (
	meaningVectorsAttachStepBound        = 100 * time.Millisecond
	meaningVectorsAttachMoveBound        = 1900 * time.Millisecond
	meaningVectorsAttachTransactionBound = 4500 * time.Millisecond
)

const meaningVectorsAttachIdleBound = 500 * time.Millisecond

// meaningVectorsAttachBounds are the step, move and transaction bounds one attach runs under
// (attachMeaningVectorPartitionInTx): the constants above, or those a test set on its store
// (Store.meaningAttachBounds).
type meaningVectorsAttachBounds struct{ step, move, transaction time.Duration }

// attachBounds are the bounds s's attaches run under: s.meaningAttachBounds where a test set them,
// and meaningVectorsAttachStepBound, meaningVectorsAttachMoveBound and
// meaningVectorsAttachTransactionBound otherwise.
func (s *Store) attachBounds() meaningVectorsAttachBounds {
	if s.meaningAttachBounds != (meaningVectorsAttachBounds{}) {
		return s.meaningAttachBounds
	}
	return meaningVectorsAttachBounds{meaningVectorsAttachStepBound, meaningVectorsAttachMoveBound, meaningVectorsAttachTransactionBound}
}

// The lines an attach writes for an operator to follow it: one that committed
// (attachMeaningVectorPartition), and one that rolled back at a bound (EnsureMeaningVectorPartitions,
// meaningVectorsAttachPassedBound).
const (
	meaningVectorsAttachedLine          = "dispatch: a meaning vector partition was attached"
	meaningVectorsAttachPassedBoundLine = "dispatch: a meaning vector partition attach passed its bound and rolled back"
)

// meaningVectorsAttachPassedBound is the error of an attach PostgreSQL ended at one of its bounds:
// the statement it was running, the timeout that ended it (statement_timeout, SQLSTATE 57014;
// transaction_timeout, 25P04; idle_in_transaction_session_timeout, 25P03) and its bound, and how
// many rows of the project the default partition held under the attach's lock, the rows it was to
// move, or -1 where it ended before it counted them.
type meaningVectorsAttachPassedBound struct {
	statement, timeout string
	bound              time.Duration
	rows               int64
	err                error
}

func (e *meaningVectorsAttachPassedBound) Error() string {
	return fmt.Sprintf("the attach's %s passed its %s of %s: %v", e.statement, e.timeout, e.bound, e.err)
}

func (e *meaningVectorsAttachPassedBound) Unwrap() error { return e.err }

// meaningVectorProjectHasPartition is true when the project p has its partition of
// meaning_vectors, named by meaning_vectors_partition_name.
const meaningVectorProjectHasPartition = `exists (
		  select 1 from pg_inherits h join pg_class c on c.oid=h.inhrelid
		   join pg_namespace n on n.oid=c.relnamespace
		  where h.inhparent='public.meaning_vectors'::regclass and n.nspname='public'
		    and c.relname=public.meaning_vectors_partition_name(p.key))`

// EnsureMeaningVectorPartitions creates missing project partitions outside request transactions.
// No Dispatch writer copies a vector into the default partition (migration 20261216010614); the
// attach moves out the rows of the project a writer outside Dispatch or a release before that one
// put there, and where those rows are more than an attach can move and scan within its bounds, it
// first drains the default partition (drainMeaningVectorsDefault), and attaches nothing in a pass
// whose drain stopped past its read of the partition's size.
func (s *Store) EnsureMeaningVectorPartitions(ctx context.Context) error {
	if drained, err := s.drainMeaningVectorsDefault(ctx); err != nil || !drained {
		return err
	}
	rows, err := s.Pool.Query(ctx, `select p.key, public.meaning_vectors_partition_name(p.key)
		from public.projects p
		where not `+meaningVectorProjectHasPartition+`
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
		if err := s.attachMeaningVectorPartition(ctx, p.key, p.table); err != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			var passed *meaningVectorsAttachPassedBound
			switch {
			case IsLockNotAvailable(err):
				slog.Info(MeaningVectorOwnerBusy, "site", "attach", "owner", p.key, "project", p.key, "error", err)
			case errors.As(err, &passed):
				slog.Warn(meaningVectorsAttachPassedBoundLine, "project", p.key, "statement", passed.statement,
					"timeout", passed.timeout, "code", ReadSQLState(err).Code(), "bound", passed.bound.String(), "rows", passed.rows, "error", err)
			default:
				slog.Error("dispatch: meaning vector partition attach failed", "project", p.key, "error", err)
			}
		}
	}
	return ctx.Err()
}

// attachMeaningVectorPartition attaches table as key's partition in a transaction of its own
// (attachMeaningVectorPartitionInTx) under s's attach bounds (attachBounds), and logs
// meaningVectorsAttachedLine, with the project, the rows it moved out of the default partition and
// how long it took, once one commits. A commit PostgreSQL ends at one of the transaction's bounds
// answers meaningVectorsAttachPassedBound too.
func (s *Store) attachMeaningVectorPartition(ctx context.Context, key, table string) error {
	started := time.Now()
	bounds := s.attachBounds()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	moved, err := attachMeaningVectorPartitionInTx(ctx, tx, key, table, bounds)
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return meaningVectorsAttachBound(ctx, "COMMIT", bounds.move, bounds.transaction, moved, err)
	}
	if moved >= 0 {
		slog.Info(meaningVectorsAttachedLine, "project", key, "rows", moved, "duration", time.Since(started))
	}
	return nil
}

// meaningVectorsAttachBound is err as meaningVectorsAttachPassedBound where PostgreSQL ended the
// attach's statement at one of its bounds, bound being that statement's statement_timeout,
// transaction the attach's transaction_timeout and rows the rows it was to move, and err as it is
// otherwise.
func meaningVectorsAttachBound(ctx context.Context, statement string, bound, transaction time.Duration, rows int64, err error) error {
	var pgErr *pgconn.PgError
	if ctx.Err() != nil || !errors.As(err, &pgErr) {
		return err
	}
	passed := &meaningVectorsAttachPassedBound{statement: statement, rows: rows, err: err}
	switch pgErr.Code {
	case "57014":
		passed.timeout, passed.bound = "statement_timeout", StatementTimeout(bound)
	case "25P04":
		passed.timeout, passed.bound = "transaction_timeout", StatementTimeout(transaction)
	case "25P03":
		passed.timeout, passed.bound = "idle_in_transaction_session_timeout", StatementTimeout(meaningVectorsAttachIdleBound)
	default:
		return err
	}
	return passed
}

// attachMeaningVectorPartitionInTx attaches table as key's partition, taking every lock without
// waiting: the attach key as a try; then the two locks ATTACH PARTITION takes, in its order, NOWAIT,
// which joins no lock queue, so no writer of the default partition queues behind the attach; and
// lock_timeout 1 ms for what is left. A refusal answers 55P03, and the next minute's pass tries
// again. ONLY, because LOCK TABLE on a partitioned table locks every partition too, which a vacuum
// or a graph build of any partition would refuse. Its first statement sets the bounds it is given:
// the transaction's (bounds.transaction, meaningVectorsAttachIdleBound) and each statement's
// (bounds.step, bounds.move). An attach PostgreSQL ends at one answers
// meaningVectorsAttachPassedBound, the transaction rolls back, leaving the default partition as it
// was, and the next minute's pass tries again. It answers how many rows it moved out of the default
// partition, or -1 where it attached nothing: another attach held the key, or the partition was
// attached already.
func attachMeaningVectorPartitionInTx(ctx context.Context, tx pgx.Tx, key, table string, bounds meaningVectorsAttachBounds) (int64, error) {
	rows := int64(-1)
	bounded := func(statement string, bound time.Duration, err error) (int64, error) {
		return -1, meaningVectorsAttachBound(ctx, statement, bound, bounds.transaction, rows, err)
	}
	step := bounds.step
	millis := func(d time.Duration) string { return strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10) }
	// transaction_timeout is set to 0 first: PostgreSQL leaves running the timer a session default
	// armed at the begin when a positive value replaces it, and arms one anew only from 0.
	if _, err := tx.Exec(ctx, `set local transaction_timeout = 0; set local transaction_timeout = `+
		millis(bounds.transaction)+
		`; set local idle_in_transaction_session_timeout = `+millis(meaningVectorsAttachIdleBound)+
		`; `+StatementTimeoutSetting(step)+`; set local lock_timeout = '1ms'`); err != nil {
		return -1, err
	}
	// The attach key serializes attach attempts without taking any lock in a project creation
	// request.
	var locked, attached bool
	var literal string
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1), exists(select 1 from pg_inherits h join pg_class c on c.oid=h.inhrelid
		join pg_namespace n on n.oid=c.relnamespace where h.inhparent='public.meaning_vectors'::regclass
		and n.nspname='public' and c.relname=$2), quote_literal($3::text)`, meaningVectorsPartitionAttachLockKey, table, key).
		Scan(&locked, &attached, &literal); err != nil {
		return bounded("read of its key and partition", step, err)
	}
	if !locked || attached {
		return -1, nil
	}
	if _, err := tx.Exec(ctx, `lock table only public.meaning_vectors in share update exclusive mode nowait`); err != nil {
		return bounded("lock of meaning_vectors", step, err)
	}
	if _, err := tx.Exec(ctx, `lock table only public.meaning_vectors_default in access exclusive mode nowait`); err != nil {
		return bounded("lock of the default partition", step, err)
	}
	child := pgx.Identifier{"public", table}.Sanitize()
	constraint := pgx.Identifier{table + "_project_check"}.Sanitize()
	// The owner seek index is built here, on the empty table, in the same round trip, so the attach
	// keeps its six statements before the move; a partition with rows gets it from a concurrent
	// build of the index pass (BuildMeaningVectorIndexes).
	seek := pgx.Identifier{table + meaningVectorOwnerSeekSuffix}.Sanitize()
	if _, err := tx.Exec(ctx, `create table `+child+` (like public.meaning_vectors including all); create index `+
		seek+` on `+child+` `+meaningVectorOwnerSeekKey); err != nil {
		return bounded("create of the partition and its owner seek index", step, err)
	}
	if _, err := tx.Exec(ctx, `alter table `+child+` add constraint `+constraint+` check (project_key = `+literal+`)`); err != nil {
		return bounded("check constraint of the partition", step, err)
	}
	if err := tx.QueryRow(ctx, `select (select count(*) from only public.meaning_vectors_default where project_key = $1),
		set_config('statement_timeout', $2, true)`, key, millis(bounds.move)).Scan(&rows, nil); err != nil {
		return bounded("count of the rows to move", step, err)
	}
	// A writer outside Dispatch, or a release before 20261216010614, wrote these rows, so a copy can
	// be older than its source: repair each moved owner after older writers drain.
	// embedding_prefix is generated, so the move names every column it writes.
	if _, err := tx.Exec(ctx, `with moved as (delete from public.meaning_vectors_default where project_key=$1
		returning project_key, kind, id, owner_id, author_kind, model, embedding),
		copied as (insert into `+child+` (project_key, kind, id, owner_id, author_kind, model, embedding)
		  select * from moved returning kind, id)
		insert into public.meaning_vectors_owner_repairs (kind, owner_id)
		select distinct kind, case when kind = 'issue' then id else split_part(id, '#', 1) end from copied`, key); err != nil {
		return bounded("move of the project's rows", bounds.move, err)
	}
	if _, err := tx.Exec(ctx, `alter table public.meaning_vectors attach partition `+child+` for values in (`+literal+`)`); err != nil {
		return bounded("ATTACH PARTITION", bounds.move, err)
	}
	return rows, nil
}
