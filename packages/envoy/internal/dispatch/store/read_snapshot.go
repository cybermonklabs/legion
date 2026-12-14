package store

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// readSnapshotOptions is the transaction a ReadSnapshot reads in: one repeatable-read snapshot that
// writes nothing.
var readSnapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// ReadSnapshot is one read-only repeatable-read transaction of the shared pool, for a read of a few
// statements each of which needs the answer of the one before, as the question-map route reads a
// source's scope, then its document's map, then that map's copies (api's readSourceQuestionMap).
// Its BEGIN goes out in the round trip of the first statements read in it, and its COMMIT in the
// round trip of the last (Pool.ReadSnapshot, Commit), so a read of three groups of statements
// spends three round trips on its connection where a transaction of BeginTx spends one more for
// each end, and holds the connection that much less.
//
// It holds one connection of the pool, as a transaction of BeginTx does: the pool refuses its
// caller a second one until it ends (ErrNestedAcquire), and it ends once, by Commit or Rollback,
// each of which gives the connection back outside any transaction. A context that carries a cut
// (asof.WithCut) or a commit step (WithBeforeCommit) reads in a transaction of the pool's own
// instead (BeginTx), which binds each statement to the cut and takes the step before its COMMIT:
// its begin, each group and its end each take a round trip of their own there.
type ReadSnapshot struct {
	// tx is the transaction each statement of the snapshot is sent in, nil once the snapshot has
	// ended: the one its first round trip began, or one of the pool's own.
	tx pgx.Tx
	// conn is the connection of a snapshot whose ends go with its statements, and release clears
	// the caller's mark of it. A transaction of the pool's own gives back its connection and clears
	// the mark itself, and has neither.
	conn    *pgxpool.Conn
	release func()
}

// ReadSnapshot opens a snapshot and sends first's statements in the round trip of its BEGIN,
// running each one's callback (pgx.QueuedQuery's Fn) as it answers. A statement or a callback that
// fails ends the snapshot, and ReadSnapshot returns its error; a caller that already holds one of
// the pool's connections is refused (ErrNestedAcquire) before anything is sent.
func (p *Pool) ReadSnapshot(ctx context.Context, first *pgx.Batch) (*ReadSnapshot, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if readsInPoolTransaction(ctx) {
		tx, err := p.begin(ctx, readSnapshotOptions)
		if err != nil {
			return nil, err
		}
		snapshot := &ReadSnapshot{tx: tx}
		if err := tx.SendBatch(ctx, first).Close(); err != nil {
			snapshot.Rollback(ctx)
			return nil, err
		}
		return snapshot, nil
	}
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	release := hold(ctx)
	opening := &pgx.Batch{}
	opening.BeginTx(readSnapshotOptions)
	opening.QueuedQueries = append(opening.QueuedQueries, first.QueuedQueries...)
	opened := conn.SendBatch(ctx, opening)
	snapshot := &ReadSnapshot{tx: opened.Tx(), conn: conn, release: release}
	if err := opened.Close(); err != nil {
		snapshot.Rollback(ctx)
		return nil, err
	}
	return snapshot, nil
}

// readsInPoolTransaction is whether ctx carries a cut, which binds each statement as the pool's
// transaction sends it, or a commit step, which only the pool's transaction takes.
func readsInPoolTransaction(ctx context.Context) bool {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return true
	}
	step, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	return step != nil
}

// Query runs one statement in the snapshot, whose rows the caller closes before the snapshot's
// next statement.
func (s *ReadSnapshot) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if s.tx == nil {
		return nil, pgx.ErrTxClosed
	}
	return s.tx.Query(ctx, sql, args...)
}

// QueryRow runs one statement of one row in the snapshot.
func (s *ReadSnapshot) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if s.tx == nil {
		return errRow{err: pgx.ErrTxClosed}
	}
	return s.tx.QueryRow(ctx, sql, args...)
}

// Commit sends last's statements and the COMMIT in one round trip, or the COMMIT alone where last
// queues none, runs each statement's callback as it answers, and ends the snapshot. It returns the
// first error of a statement, a callback or the COMMIT, and the snapshot has ended either way.
func (s *ReadSnapshot) Commit(ctx context.Context, last *pgx.Batch) error {
	if s.tx == nil {
		return pgx.ErrTxClosed
	}
	defer s.Rollback(ctx)
	if s.conn == nil {
		if err := s.tx.SendBatch(ctx, last).Close(); err != nil {
			return err
		}
		return s.tx.Commit(ctx)
	}
	if last.Len() == 0 {
		return s.tx.Commit(ctx)
	}
	closing := &pgx.Batch{QueuedQueries: slices.Clone(last.QueuedQueries)}
	closing.Queue("commit")
	return s.tx.SendBatch(ctx, closing).Close()
}

// Rollback ends a snapshot Commit has not ended, and does nothing to one that has ended. A
// transaction of the pool's own rolls back as one of BeginTx does. Any other rolls back where it is
// still open, on a context the end of ctx does not end, bounded by readRollbackTimeout, so a
// request that ended while its snapshot was open leaves the pool its connection; pgx closes a
// connection whose rollback fails, which the pool discards on its release, so no connection goes
// back inside a transaction.
func (s *ReadSnapshot) Rollback(ctx context.Context) {
	tx, conn := s.tx, s.conn
	if tx == nil {
		return
	}
	s.tx, s.conn = nil, nil
	if conn == nil {
		_ = tx.Rollback(ctx)
		return
	}
	if s.release != nil {
		defer s.release()
	}
	defer conn.Release()
	if pg := conn.Conn().PgConn(); pg.IsClosed() || pg.TxStatus() == 'I' {
		return
	}
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackTimeout)
	defer cancel()
	_ = tx.Rollback(rollback)
}
