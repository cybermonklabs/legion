package docs

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	compactionSweepLease  = "document-compaction"
	compactionSweepPeriod = time.Hour
)

// RunCompactionSweep compacts, once an aligned period across every process that serves the
// database and across restarts (duty.Exclusive, compactionSweepLease), every document due a
// compaction by the queue's own rule (checkCompaction): a row after its first older than
// compactMaxTailAge, or compactMinRows of them older than compactTail. It runs until ctx ends.
// The interval defaults to compactionSweepPeriod (one hour) when zero. The first tick is at
// start, so a document a restart dropped from the queue is swept at once unless some process
// has already swept this period. Later ticks come once per interval. It runs whether or not
// NATS is configured: compaction keeps text a write deleted out of doc_updates and its backups,
// and needs nothing but the database.
// leases is required, as it is of every leased loop.
func (s *Service) RunCompactionSweep(ctx context.Context, leases duty.Leases, interval time.Duration) {
	interval = cmp.Or(interval, compactionSweepPeriod)
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunLeasedTo(ctx, s.logger, leases, compactionSweepLease, interval, duty.TickAtStart, s.compactionSweepPass)
}

func (s *Service) compactionSweepPass(ctx context.Context) {
	pool, err := s.store.Pool.Compaction()
	if err != nil {
		s.log().Error("dispatch: document compaction sweep", "error", err)
		return
	}
	rooms, err := compactionCandidates(ctx, pool)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: document compaction sweep", "error", err)
		}
		return
	}
	compacted, deleted, left, forgotten := 0, 0, 0, 0
	leave := func(room string) {
		s.compactions.note(room)
		left++
	}
	for _, room := range rooms {
		if ctx.Err() != nil {
			return
		}
		attempt := s.tryCompaction(ctx, room, false)
		switch attempt.try {
		case tryCompacted:
			compacted++
			deleted += attempt.deleted
		case tryLater:
			leave(room)
		case tryNotDue:
			if attempt.check.later > 0 {
				continue
			}
			removed, err := forgetCompactionCandidate(ctx, pool, room)
			if err != nil {
				s.warnCompaction(ctx, warnCompactionForget, room, err)
			} else if removed {
				forgotten++
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	s.log().Info("dispatch: document compaction sweep",
		"candidates", len(rooms), "compacted", compacted, "rows_deleted", deleted, "left_to_queue", left,
		"forgotten", forgotten)
}

func compactionCandidates(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `select artifact_id::text from doc_compaction_owed`)
	if err != nil {
		return nil, fmt.Errorf("list the documents to compact: %w", err)
	}
	rooms, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the documents to compact: %w", err)
	}
	return rooms, nil
}

const warnCompactionForget = "dispatch: take a document with nothing to fold off the compaction sweep's list"

func forgetCompactionCandidate(ctx context.Context, pool *pgxpool.Pool, room string) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin forget the document's compaction entry: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return false, err
	}
	result, err := tx.Exec(ctx, `
		delete from doc_compaction_owed where artifact_id = $1
			and not exists (select 1 from doc_updates where artifact_id = $1 offset 1)
	`, room)
	if err != nil {
		return false, fmt.Errorf("forget the document's compaction entry: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit forget the document's compaction entry: %w", err)
	}
	return result.RowsAffected() > 0, nil
}
