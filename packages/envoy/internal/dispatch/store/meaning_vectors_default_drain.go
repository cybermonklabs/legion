package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// meaningVectorsDefaultDrainPages is the size of the meaning vectors' default partition, in pages,
// past which the index pass drains it before any attach (drainMeaningVectorsDefault). An attach
// (attachMeaningVectorPartitionInTx) reads every page of the default partition in ATTACH
// PARTITION's scan and moves the project's rows out with their vectors, read from their TOAST
// pages, each statement under meaningVectorsAttachMoveBound (1.9 s): a default partition of this
// many pages, all of one project, moves and attaches under it cold
// (TestAnAttachOfADefaultPartitionAtTheDrainSizeKeepsItsBoundCold), where 35,916 pages of one
// project, as the recipe's meaning smoke staged, took the scan alone about 24.7 s at 0.687 ms a page.
const meaningVectorsDefaultDrainPages = 32

// meaningVectorsDefaultDrainRows is how many rows of the default partition one batch of the drain
// walks by its primary key: each row's heap page on its own at worst, 0.69 s at 0.687 ms a page,
// within the batch's statement bound.
const meaningVectorsDefaultDrainRows = 1000

// meaningVectorsDefaultDrainBounds bounds each transaction of the drain's walk and its truncate
// under the 5 s every transaction of the server keeps: transaction_timeout ends the whole
// transaction's work on the server at 4.5 s, set to 0 first because PostgreSQL leaves running the
// timer a session default armed at the begin when a positive value replaces it, and arms one anew
// only from 0; statement_timeout ends each statement at 3.5 s, before it; and each lock is a try.
const meaningVectorsDefaultDrainBounds = `set local transaction_timeout = 0; set local transaction_timeout = '4500ms'; set local statement_timeout = '3500ms'; set local lock_timeout = '1ms'`

// meaningVectorsDefaultMarkBounds bounds the mark's transaction (markMeaningVectorsDefaultWalk),
// whose SHARE UPDATE EXCLUSIVE lock of the default partition, the lock a vacuum takes, waits up to
// 2 s: past the deadlock_timeout (1 s by default, production's included) after which PostgreSQL
// cancels a routine autovacuum that holds a lock a waiter needs, as a large write into the
// partition starts one, where a NOWAIT request would be refused for as long as the vacuum runs.
// That lock conflicts with no read's or write's (ACCESS SHARE, ROW EXCLUSIVE), so none queues
// behind its wait. The SHARE lock the mark then takes is NOWAIT: a SHARE request that waited
// would queue behind it every write whose plan keeps the partition, an UPDATE or DELETE of
// meaning_vectors the planner does not prune from it among them (meaning_vectors_sync's delete of
// the copy of a source whose owner is gone), whether or not it finds a row there.
// transaction_timeout 2.1 s, set to 0 first, ends the whole transaction.
const meaningVectorsDefaultMarkBounds = `set local transaction_timeout = 0; set local transaction_timeout = '2100ms'; set local statement_timeout = '2100ms'; set local lock_timeout = '2s'`

// meaningVectorsDefaultMarkTries is how many times the drain tries its mark, each a transaction of
// its own under meaningVectorsDefaultMarkBounds, before it stops for the pass: a try fails where
// its SHARE UPDATE EXCLUSIVE request waits past its 2 s, behind a vacuum PostgreSQL did not cancel
// (one against wraparound) or another holder, which the next try may outlast, and at once where
// its SHARE NOWAIT request meets a write of the partition in flight, which the next try, coming
// right after it, gets past only where that write has committed by then.
const meaningVectorsDefaultMarkTries = 3

// The lines a drain writes: meaningVectorsDefaultDrainedLine at INFO once it truncated the default
// partition, with the rows it walked, its batches, the partition's size before and how long it
// took; meaningVectorsDefaultDrainStoppedLine at INFO for a drain a held lock or a row written into
// the partition during its walk stopped, with the step and why; and
// meaningVectorsDefaultDrainPassedBoundLine at WARN for a step PostgreSQL ended at one of its
// bounds, with the step, the SQLSTATE (code) and the error. A drain that stops truncates nothing,
// and the next pass finishes it.
const (
	meaningVectorsDefaultDrainedLine          = "dispatch: the meaning vectors' default partition was drained"
	meaningVectorsDefaultDrainStoppedLine     = "dispatch: a drain of the meaning vectors' default partition stopped; the next pass drains again"
	meaningVectorsDefaultDrainPassedBoundLine = "dispatch: a drain of the meaning vectors' default partition passed its bound and rolled back"
)

// meaningVectorsDefaultKey is a row of the default partition by its primary key, where a drain's
// walk stands, with the owner of that row's copy.
type meaningVectorsDefaultKey struct{ project, kind, id, owner string }

// drainMeaningVectorsDefault empties the meaning vectors' default partition where it holds more
// than meaningVectorsDefaultDrainPages pages, so the attaches after it scan an empty partition and
// move nothing. No function of the schema writes a row there (migration 20261216010614): its rows
// are copies a release before that one, or a writer outside Dispatch, wrote, each of an owner whose
// project has no partition of its own attached, each derived from its source in embeddings. In
// short transactions it marks the partition's count of written rows
// (markMeaningVectorsDefaultWalk), walks its rows by its primary key and queues an owner repair for
// the owner of each, awaiting its project's partition (queueMeaningVectorsDefaultOwners), which
// writes the owner's copies from their sources once that partition is attached, and then truncates
// the partition where the count still stands at its mark (truncateMeaningVectorsDefault), since a
// row written after the mark is one the walk may not have met. The copies stay in the partition
// until the truncate, and the repairs a stopped walk queued are written again by the next walk, so
// a drain stopped at any step loses nothing and a later pass finishes it: a walk that ended but
// whose truncate a held lock refused leaves its mark in s.meaningDefaultWalked, and the next pass
// on this process tries the truncate alone while the count stands there. A held lock, a row
// written during the walk or a bound PostgreSQL ends a step at stops the drain with its line; any
// other error is answered. It answers whether the attaches may run: a pass whose drain stopped
// attaches nothing, since its attaches would hold the partition ACCESS EXCLUSIVE for up to their
// move bound, in front of every reader of meaning_vectors, and fail. A refused read of the size is
// the exception: only a transaction that holds or awaits the partition ACCESS EXCLUSIVE refuses
// it, and each attach asks for that lock NOWAIT, so the attaches meet the same refusal and log it
// for their projects.
func (s *Store) drainMeaningVectorsDefault(ctx context.Context) (bool, error) {
	var pages int64
	err := s.Pool.QueryRow(ctx, `select set_config('lock_timeout', '1ms', true), set_config('statement_timeout', '3500', true),
		pg_relation_size('public.meaning_vectors_default') / current_setting('block_size')::bigint`).Scan(nil, nil, &pages)
	if err != nil {
		return IsLockNotAvailable(err), meaningVectorsDefaultDrainStopped(ctx, "read of the partition's size", err)
	}
	if pages <= meaningVectorsDefaultDrainPages {
		return true, nil
	}
	started := time.Now()
	if mark := s.meaningDefaultWalked.Load(); mark != 0 {
		truncated, err := s.truncateMeaningVectorsDefault(ctx, mark)
		if err != nil {
			return false, meaningVectorsDefaultDrainStopped(ctx, "truncate", err)
		}
		s.meaningDefaultWalked.Store(0)
		if truncated {
			slog.Info(meaningVectorsDefaultDrainedLine, "rows", 0, "batches", 0, "pages", pages, "duration", time.Since(started))
			return true, nil
		}
	}
	var mark int64
	for try := 1; ; try++ {
		mark, err = s.markMeaningVectorsDefaultWalk(ctx)
		if err == nil || !IsLockNotAvailable(err) || try == meaningVectorsDefaultMarkTries {
			break
		}
	}
	if err != nil {
		return false, meaningVectorsDefaultDrainStopped(ctx, "mark of its walk", err)
	}
	if _, err := s.truncateMeaningVectorsDefault(ctx, mark); err != nil {
		return false, meaningVectorsDefaultDrainStopped(ctx, "truncate", err)
	}
	var walked, batches int64
	var at meaningVectorsDefaultKey
	for {
		rows, last, err := s.queueMeaningVectorsDefaultOwners(ctx, at)
		if err != nil {
			return false, meaningVectorsDefaultDrainStopped(ctx, "batch of its walk", err)
		}
		walked += rows
		batches++
		if rows < meaningVectorsDefaultDrainRows {
			break
		}
		at = last
	}
	s.meaningDefaultWalked.Store(mark)
	truncated, err := s.truncateMeaningVectorsDefault(ctx, mark)
	if err != nil {
		return false, meaningVectorsDefaultDrainStopped(ctx, "truncate", err)
	}
	s.meaningDefaultWalked.Store(0)
	if !truncated {
		slog.Info(meaningVectorsDefaultDrainStoppedLine, "step", "truncate", "reason", "a row was written into the partition during the walk", "rows", walked)
		return false, nil
	}
	slog.Info(meaningVectorsDefaultDrainedLine, "rows", walked, "batches", batches, "pages", pages, "duration", time.Since(started))
	return true, nil
}

// meaningVectorsDefaultDrainStopped logs a drain that stopped at step for err and answers nil, where
// a lock another transaction holds refused it (55P03) or PostgreSQL ended it at one of its bounds
// (57014, 25P04); it answers err otherwise.
func meaningVectorsDefaultDrainStopped(ctx context.Context, step string, err error) error {
	if ctx.Err() != nil {
		return err
	}
	switch code := SQLState(err); {
	case IsLockNotAvailable(err):
		slog.Info(meaningVectorsDefaultDrainStoppedLine, "step", step, "reason", "a lock another transaction holds", "error", err)
		return nil
	case code == "57014" || code == "25P04":
		slog.Warn(meaningVectorsDefaultDrainPassedBoundLine, "step", step, "code", code, "error", err)
		return nil
	}
	return fmt.Errorf("drain the meaning vectors' default partition: %s: %w", step, err)
}

// markMeaningVectorsDefaultWalk answers the next value of meaning_vectors_default_writes (migration
// 20261218031417), which counts each row written into the default partition, taken in a transaction
// of its own under meaningVectorsDefaultMarkBounds while it holds the partition in SHARE mode, which
// no transaction with a write of the partition open holds beside it: every row written before the
// mark is committed, so a walk after it meets it, and every row written after it moves the count
// past the mark. It waits only for SHARE UPDATE EXCLUSIVE, behind which no read or write queues,
// and asks for SHARE NOWAIT once it holds that: a write in flight refuses it with 55P03, the
// SQLSTATE a lock_timeout ends the first wait with, and the drain takes either for a failed try.
func (s *Store) markMeaningVectorsDefaultWalk(ctx context.Context) (int64, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, meaningVectorsDefaultMarkBounds); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `lock table only public.meaning_vectors_default in share update exclusive mode`); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `lock table only public.meaning_vectors_default in share mode nowait`); err != nil {
		return 0, err
	}
	var mark int64
	if err := tx.QueryRow(ctx, `select nextval('public.meaning_vectors_default_writes')`).Scan(&mark); err != nil {
		return 0, err
	}
	return mark, tx.Commit(ctx)
}

// queueMeaningVectorsDefaultOwners walks, in a transaction of its own, the next
// meaningVectorsDefaultDrainRows rows of the default partition after at by its primary key, and
// queues an owner repair for each owner of their copies but at's own, which the batch before
// queued, awaiting the copy's project's partition where that project exists, as an attach queues
// one for each owner it moves; a copy of an owner another project now holds is that project's to
// write, which the repair reads from the owner. It answers how many rows it walked and the last.
func (s *Store) queueMeaningVectorsDefaultOwners(ctx context.Context, at meaningVectorsDefaultKey) (int64, meaningVectorsDefaultKey, error) {
	var last meaningVectorsDefaultKey
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, last, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, meaningVectorsDefaultDrainBounds); err != nil {
		return 0, last, err
	}
	var rows int64
	err = tx.QueryRow(ctx, `
		with batch as (
			select project_key, kind, id, case when kind = 'issue' then id else split_part(id, '#', 1) end as owner
			  from only public.meaning_vectors_default
			 where (project_key, kind, id) > ($1::text, $2::text, $3::text)
			 order by project_key, kind, id limit $4
		), queued as (
			insert into public.meaning_vectors_owner_repairs (kind, owner_id, awaiting_partition)
			select distinct b.kind, b.owner, p.key
			  from batch b left join public.projects p on p.key = b.project_key
			 where (b.kind, b.owner) is distinct from ($2::text, $5::text)
		)
		select count(*) over (), project_key, kind, id, owner from batch
		 order by project_key desc, kind desc, id desc limit 1`,
		at.project, at.kind, at.id, meaningVectorsDefaultDrainRows, at.owner).Scan(&rows, &last.project, &last.kind, &last.id, &last.owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, at, tx.Commit(ctx)
	}
	if err != nil {
		return 0, last, err
	}
	return rows, last, tx.Commit(ctx)
}

// truncateMeaningVectorsDefault truncates the default partition, in one short transaction under
// meaningVectorsDefaultDrainBounds that takes it ACCESS EXCLUSIVE NOWAIT, so no reader of the
// partition queues behind a waiting request and one that comes while it holds the lock waits for
// that transaction alone, where meaning_vectors_default_writes still stands at mark: every row in
// it was there when markMeaningVectorsDefaultWalk marked it and the walk met it. It answers false,
// and truncates nothing, where a row was written since.
func (s *Store) truncateMeaningVectorsDefault(ctx context.Context, mark int64) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, meaningVectorsDefaultDrainBounds); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `lock table only public.meaning_vectors_default in access exclusive mode nowait`); err != nil {
		return false, err
	}
	var unwritten bool
	if err := tx.QueryRow(ctx, `select last_value = $1 and is_called from public.meaning_vectors_default_writes`, mark).Scan(&unwritten); err != nil {
		return false, err
	}
	if !unwritten {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `truncate only public.meaning_vectors_default`); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
