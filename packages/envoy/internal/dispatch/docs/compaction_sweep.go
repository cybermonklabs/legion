package docs

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const (
	compactionSweepLease  = "document-compaction"
	compactionSweepPeriod = time.Hour
)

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
	compacted, deleted, left, elsewhere, forgotten := 0, 0, 0, 0, 0
	var unfoldable unfoldableDocuments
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
		case tryElsewhere:
			elsewhere++
		case tryUnfoldable:
			unfoldable.add(attempt)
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
		"left_to_owner", elsewhere, "forgotten", forgotten)
	unfoldable.log(s)
}

const logUnfoldable = "dispatch: documents whose stored updates do not fold"

type unfoldableDocuments struct {
	documents, rows int
	bytes           int64
}

func (u *unfoldableDocuments) add(attempt compactionAttempt) {
	u.documents++
	u.rows += attempt.unfoldableRows
	u.bytes += attempt.unfoldableBytes
}

func (u unfoldableDocuments) log(s *Service) {
	s.log().Info(logUnfoldable, "documents", u.documents, "rows", u.rows, "bytes", u.bytes)
}

func compactionCandidates(ctx context.Context, pool store.SeparatePool) ([]string, error) {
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

func forgetCompactionCandidate(ctx context.Context, pool store.SeparatePool, room string) (bool, error) {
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
