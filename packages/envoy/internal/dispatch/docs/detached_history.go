package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// detachedHistoryBatchBytes and detachedHistoryBatchRows bound one batch of the deleter of the
// history rebuilds detach from their documents (deleteDetachedBatch). A delete reads and deletes
// every TOAST chunk of a row's bytes, and cold that costs about what reading them does: the delete
// of a decode-cap history of 126 rows and 27,967,738 bytes, its shared buffers emptied first, read
// 3,598 pages and ran 241 ms, 2.712 s charged at 687 us a page read, about 97 ms a MB. A batch of
// 16 MiB is then about 1.6 s charged, and its row bound keeps the heap pages and index entries of
// many small rows to at most 1,000 pages, 0.7 s, so a batch stays well within 5 s cold. A row
// larger than the byte bound is a batch alone.
const (
	detachedHistoryBatchBytes = 16 << 20
	detachedHistoryBatchRows  = 1000
)

// deleteDetachedBatchStatement deletes one batch of the doc_updates rows rebuilds detached from
// their documents (artifact_id null, RebuildTx): of at most $2 such rows, the first and as many
// more as keep the batch within $1 bytes, and answers how many rows and bytes it deleted. It takes
// its rows with FOR UPDATE SKIP LOCKED, so two deleters at once delete apart and neither waits for
// the other's rows; a row it locked and did not delete is free at its commit. octet_length reads a
// TOASTed update's size from its pointer, so choosing the batch reads none of its bytes.
const deleteDetachedBatchStatement = `
	with deleted as (
		delete from doc_updates
		where artifact_id is null and ctid = any(array(
			select ctid from (
				select ctid, bytes, sum(bytes) over (order by ctid) - bytes as before
				from (
					select ctid, octet_length(update)::bigint as bytes
					from doc_updates
					where artifact_id is null
					limit $2
					for update skip locked
				) locked
			) sized
			where before = 0 or before + bytes <= $1
		))
		returning octet_length(update)::bigint as bytes
	)
	select count(*), coalesce(sum(bytes), 0)::bigint from deleted`

// deleteDetachedBatch deletes one batch of detached history on pool (deleteDetachedBatchStatement),
// in a transaction of its own, and answers how many rows and bytes it deleted: no row when none
// was left to it.
func deleteDetachedBatch(ctx context.Context, pool *pgxpool.Pool, bytes int64) (int64, int64, error) {
	var rows, deleted int64
	if err := pool.QueryRow(ctx, deleteDetachedBatchStatement, bytes, detachedHistoryBatchRows).Scan(&rows, &deleted); err != nil {
		return 0, 0, fmt.Errorf("delete a batch of detached document history: %w", err)
	}
	return rows, deleted, nil
}

// deleteDetachedHistory deletes the history rebuilds detached from their documents, batch after
// batch (deleteDetachedBatch) on the compaction pool, until none is left, ctx ends or the service
// stops accepting work, and answers how many rows and bytes it deleted. A batch that does not
// commit, its process ended or its statement failed, deletes nothing, and every row a pass leaves
// stays detached, which no reader selects, until the next pass: the next rebuild's
// (deleteDetachedLater) or the next compaction sweep's (compactionSweepPass), which runs as a
// process starts.
func (s *Service) deleteDetachedHistory(ctx context.Context) (int64, int64, error) {
	pool, err := s.store.Pool.Compaction()
	if err != nil {
		return 0, 0, err
	}
	budget := s.detachedBatchBytes
	if budget <= 0 {
		budget = detachedHistoryBatchBytes
	}
	var rows, bytes int64
	for !s.stopping.Load() && ctx.Err() == nil {
		batchRows, batchBytes, err := deleteDetachedBatch(ctx, pool, budget)
		if err != nil {
			return rows, bytes, err
		}
		if batchRows == 0 {
			break
		}
		rows += batchRows
		bytes += batchBytes
	}
	return rows, bytes, ctx.Err()
}

// deleteDetachedLater runs deleteDetachedHistory on a goroutine of its own, outside every
// transaction and lock, once a rebuild's transaction has committed (Ledger.Commit). One runs at a
// time in a process: a rebuild that commits while it runs has it make one more pass, which finds
// that rebuild's rows. It is counted in detachedDeletes, which Shutdown joins, and stops at its
// batch once the service stops accepting work.
func (s *Service) deleteDetachedLater() {
	s.detachedMu.Lock()
	defer s.detachedMu.Unlock()
	if s.holdDetachedDeletes {
		return
	}
	if s.detachedRunning {
		s.detachedAgain = true
		return
	}
	if !s.admit(&s.detachedDeletes) {
		return
	}
	s.detachedRunning = true
	go s.runDetachedDeletes()
}

func (s *Service) runDetachedDeletes() {
	defer s.detachedDeletes.Done()
	for {
		s.logDetachedDeletes(s.deleteDetachedHistory(context.Background()))
		s.detachedMu.Lock()
		if !s.detachedAgain || s.stopping.Load() {
			s.detachedRunning = false
			s.detachedMu.Unlock()
			return
		}
		s.detachedAgain = false
		s.detachedMu.Unlock()
	}
}

// logDetachedDeletes logs what a pass of deleteDetachedHistory deleted, and its failure.
func (s *Service) logDetachedDeletes(rows, bytes int64, err error) {
	if rows > 0 {
		s.log().Info("dispatch: deleted the history rebuilds detached from their documents", "rows", rows, "bytes", bytes)
	}
	if err != nil {
		s.log().Warn("dispatch: the history rebuilds detached from their documents stays for the next pass", "error", LoggedFault(err))
	}
}
