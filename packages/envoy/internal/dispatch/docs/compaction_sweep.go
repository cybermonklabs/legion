package docs

// The compaction sweep: the hourly pass over every document with rows to fold, as
// doc_compaction_owed names them, which compacts what the compaction queue never saw or let go -
// the rooms a restart, a Shutdown or a Quiesce dropped from it, and the documents another process
// wrote and never loaded here.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

// compactionSweepLease names the lease a sweep pass runs under, and compactionSweepPeriod the
// period one pass serves in production (duty.Exclusive): a pass reads the rows of every document
// with rows to fold, so two envoy-dispatch processes sweeping, or one process sweeping again after
// a restart, inside one aligned hour is that whole read again for what the queue already compacts.
const (
	compactionSweepLease  = "document-compaction"
	compactionSweepPeriod = time.Hour
)

// RunCompactionSweep runs RunCompactionSweepEvery at compactionSweepPeriod even without NATS.
// Its startup tick and later periods use compactionSweepLease to cover work dropped by a
// process-local compaction queue. Tests can pass a different period to RunCompactionSweepEvery.
func (s *Service) RunCompactionSweep(ctx context.Context, leases duty.Leases) {
	s.RunCompactionSweepEvery(ctx, compactionSweepPeriod, leases)
}

// RunCompactionSweepEvery compacts, once an aligned period across every process that serves the
// database and across restarts (duty.Exclusive, compactionSweepLease), every document due a
// compaction by the queue's own rule (checkCompaction): a row after its first older than
// compactMaxTailAge, or compactMinRows of them older than compactTail. It runs until ctx ends. Its
// ticks are duty.RunLeased's, a ticker's of period: the first at the moment it starts, so a
// document a restart dropped from the queue is swept at once unless some process has already swept
// this period, then one each period, which falls in the next aligned period while a pass takes
// less than one. period is compactionSweepPeriod, the hour, in production; only an end-to-end
// test hands another. It runs whether or not NATS is configured: the compaction is what keeps text
// a write deleted out of doc_updates and its backups, and it needs nothing but the database.
// leases is required, as it is of every leased loop.
func (s *Service) RunCompactionSweepEvery(ctx context.Context, period time.Duration, leases duty.Leases) {
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunLeasedTo(ctx, s.logger, leases, compactionSweepLease, period, duty.TickAtStart, s.compactionSweepPass)
}

// compactionSweepPass lists the documents with rows to fold (compactionCandidates) and tries each
// one's compaction as the queue's check does (tryCompaction): compacted when due, under the tail
// rule and without waiting for its lock, one at a time on the compaction pool. The list is read
// whole before the first compaction, so no cursor holds a connection while one runs. A listed
// document with no row after its first - one a prune or an artifact's deletion left, or one another
// process compacted - is taken off the list (forgetCompactionCandidate). A try that should be made
// again later - a compaction that found the room's lock held or another writer changing its rows
// (compactBusy, compactDropped), or a check or compaction that failed - is handed to this service's
// compaction queue rather than retried here: the queue retries it with backoff, and the pass goes
// on to the next document. It ends at the document it is on once ctx ends.
//
// A pass that runs to its end logs, on a line of its own (logUnfoldable), the documents whose rows
// it left as stored because they do not fold at their current fold point: those it found so
// (compactUnfoldable) and those it skipped because the negative cache already holds that fold point
// (knownUnfoldable), with their rows at or below it and those rows' bytes. Nothing else counts
// them, and their rows stay in doc_updates whole.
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
		"forgotten", forgotten)
	unfoldable.log(s)
}

// logUnfoldable is the message of a sweep pass's line of the documents whose rows do not fold.
const logUnfoldable = "dispatch: documents whose stored updates do not fold"

// unfoldableDocuments is what one sweep pass found of the documents whose rows do not fold: how
// many, and their rows at or below the fold point and those rows' bytes.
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

// compactionCandidates lists every document doc_compaction_owed names: the documents an append
// gave a row after their first that no compaction has folded since (appendUpdatesStatement,
// through appendWrites; writeCompaction). It reads that table alone, so the pass reads no row of a
// document with nothing to fold, and it drains the list before it returns.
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

// forgetCompactionCandidate takes room off the sweep's list when it holds no row after its first,
// and reports whether it did. It deletes in one transaction on pool under the document's lock
// (lockDocumentRoom), which every append that names a document takes too, so an append committing
// meanwhile either committed before the delete reads the rows, which then keeps the entry, or
// names the document again after it.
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
