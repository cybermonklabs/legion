package store

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/poolguard"
)

// ReadSnapshot shares BEGIN and COMMIT round trips with its first and last batches. Where a request's
// viewer is resolved in the snapshot (TransactionViewerSource), the first batch takes a round trip of
// its own. TakeReadSnapshot keeps the connection until Release, including after Commit.
type ReadSnapshot struct {
	tx            *classedTx
	conn          *pgxpool.Conn
	release       func()
	rollbackBound time.Duration
	releaseOnEnd  bool
}

// ReadSnapshot opens and runs first in one exchange, then releases its connection on Commit or Rollback.
// Every batch item is copied and judged before acquisition. A panic also releases the connection. On a
// request pool the snapshot carries its viewer and role, as BeginTx's transaction does.
func (p *Pool) ReadSnapshot(ctx context.Context, first *pgx.Batch) (*ReadSnapshot, error) {
	return p.readSnapshot(ctx, first, false)
}

// ReadSnapshotInOneTrip runs batch in a snapshot of its own, and begins and commits it in the same exchange. An error
// in the batch skips the commit, and the snapshot is rolled back before its connection goes back to the pool. Where a
// request's viewer is resolved in the snapshot, it takes the round trips of ReadSnapshot and Commit. An error that a
// callback makes itself is kept from pgx, as SendBatchInOneTrip keeps it.
func (p *Pool) ReadSnapshotInOneTrip(ctx context.Context, batch *pgx.Batch) error {
	kept, prepared := keepOwnErrors(batch)
	snapshot, err := p.readSnapshot(ctx, prepared, true)
	if err == nil {
		defer snapshot.Release(ctx)
		if !snapshot.tx.closed {
			err = snapshot.Commit(ctx, &pgx.Batch{})
		}
	}
	if kept.own != nil {
		return kept.own
	}
	return err
}

func (p *Pool) readSnapshot(ctx context.Context, first *pgx.Batch, whole bool) (*ReadSnapshot, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	target, viewer, source, err := p.routeTransaction(ctx, snapshotOptions)
	if err != nil {
		return nil, err
	}
	if viewer != nil {
		if err := requireBatchRules(ctx, first); err != nil {
			return nil, err
		}
	}
	first, classes, err := prepareSnapshotBatch(ctx, first)
	if err != nil {
		return nil, err
	}
	return restartingViewer(ctx, source, func(ctx context.Context, source TransactionViewerSource) (*ReadSnapshot, error) {
		return target.openReadSnapshot(ctx, first, classes, viewer, source, whole)
	})
}

func (p *Pool) openReadSnapshot(ctx context.Context, first *pgx.Batch, classes []Class, viewer *viewerSettings, source TransactionViewerSource, whole bool) (*ReadSnapshot, error) {
	snapshot, err := p.takeReadSnapshot(ctx, AbortedStatementBound, "ReadSnapshot")
	if err != nil {
		return nil, err
	}
	opened := false
	defer func() {
		if !opened {
			snapshot.Release(ctx)
		}
	}()
	snapshot.releaseOnEnd = true
	if err := snapshot.begin(ctx, first, classes, p.request, viewer, source, whole); err != nil {
		return nil, err
	}
	opened = true
	return snapshot, nil
}

// TakeReadSnapshot takes and marks a checked connection without beginning a transaction.
// Begin sends the opening batch; Commit ends the transaction but Release returns the connection.
// A request pool refuses it.
func (p *Pool) TakeReadSnapshot(ctx context.Context, rollbackBound time.Duration) (*ReadSnapshot, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if err := p.refuseOnRequest("TakeReadSnapshot"); err != nil {
		return nil, err
	}
	return p.takeReadSnapshot(ctx, rollbackBound, "TakeReadSnapshot")
}

func (p *Pool) takeReadSnapshot(ctx context.Context, rollbackBound time.Duration, method string) (*ReadSnapshot, error) {
	if err := p.conn.CheckContext(ctx, method); err != nil {
		return nil, err
	}
	conn, err := checkedConn(ctx, p.pgxFor(ctx))
	if err != nil {
		return nil, err
	}
	return &ReadSnapshot{conn: conn, release: poolguard.Hold(ctx), rollbackBound: rollbackBound}, nil
}

func prepareSnapshotBatch(ctx context.Context, first *pgx.Batch) (*pgx.Batch, []Class, error) {
	if err := refuseBatchBegin(first); err != nil {
		return nil, nil, err
	}
	copied := AttemptFrom(ctx).batch(first)
	for _, item := range copied.QueuedQueries {
		item.Arguments = slices.Clone(item.Arguments)
	}
	classes, err := newSnapshotState().judgeBatch(copied)
	return copied, classes, err
}

// Begin opens the Snapshot and runs first in the same exchange on its held connection.
func (s *ReadSnapshot) Begin(ctx context.Context, first *pgx.Batch) error {
	if s.conn == nil || s.tx != nil {
		return pgx.ErrTxClosed
	}
	first, classes, err := prepareSnapshotBatch(ctx, first)
	if err != nil {
		return err
	}
	return s.begin(ctx, first, classes, nil, nil, nil, false)
}

func (s *ReadSnapshot) begin(ctx context.Context, first *pgx.Batch, classes []Class, request *requestPart, viewer *viewerSettings, source TransactionViewerSource, whole bool) error {
	opening := &pgx.Batch{}
	opening.BeginTx(snapshotOptions)
	if viewer != nil {
		opening.QueuedQueries = append(opening.QueuedQueries, viewer.statement())
	}
	if viewer != nil && source == nil {
		observation, _ := observeViewedBatch(ctx, beginText(snapshotOptions))
		opening.QueuedQueries = append(opening.QueuedQueries, observation...)
	}
	if source == nil {
		opening.QueuedQueries = append(opening.QueuedQueries, AttemptFrom(ctx).faultedBatch(first).QueuedQueries...)
		if whole {
			opening.Queue("commit")
		}
	}
	if err := refuseBatchMode(s.conn.Conn(), opening); err != nil {
		return err
	}
	state := newSnapshotState()
	state.runUnder(request, viewer)
	s.tx = newClassedTx(ctx, nil, state)
	if source == nil {
		state.recordBatch(first, classes)
		s.tx.observer.seeBatch(ctx, first)
		return s.open(ctx, opening)
	}
	if err := s.open(ctx, opening); err != nil {
		return err
	}
	if err := s.tx.takeViewer(ctx, snapshotOptions, viewer, source); err != nil || first.Len() == 0 {
		return err
	}
	return s.tx.SendBatch(ctx, first).Close()
}

func (s *ReadSnapshot) open(ctx context.Context, opening *pgx.Batch) error {
	state := s.tx.state
	defer state.send()()
	defer func() {
		if s.tx.inner == nil {
			state.end()
		}
	}()
	results := s.conn.SendBatch(ctx, opening)
	s.tx.inner = results.Tx()
	err := results.Close()
	state.attempt.refused(err, AtBatchItem)
	if err == nil && s.conn.Conn().PgConn().TxStatus() == 'I' {
		state.end()
	}
	return err
}

var closedSnapshotTransaction = &classedTx{closed: true}

// Tx is the snapshot's transaction, for a helper that takes one. Before Begin and after its end it answers
// ErrTxClosed.
func (s *ReadSnapshot) Tx() pgx.Tx {
	if s.tx == nil {
		return closedSnapshotTransaction
	}
	return s.tx
}

func (s *ReadSnapshot) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return s.Tx().Query(ctx, sql, args...)
}

func (s *ReadSnapshot) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.Tx().QueryRow(ctx, sql, args...)
}

func (s *ReadSnapshot) Commit(ctx context.Context, last *pgx.Batch) error {
	if s.tx == nil {
		return pgx.ErrTxClosed
	}
	if s.releaseOnEnd {
		defer s.Release(ctx)
	}
	if accesslog.ClientEnded(ctx) {
		return ctx.Err()
	}
	return s.tx.commitReadBatch(ctx, last)
}

// Rollback ends an open transaction and releases the connection.
func (s *ReadSnapshot) Rollback(ctx context.Context) { s.Release(ctx) }

// Release rolls back an open transaction and returns the connection, even if ctx is cancelled.
// An argument that calls Release while it is being encoded panics with RefusedMethodError.
func (s *ReadSnapshot) Release(ctx context.Context) {
	if s.conn == nil {
		return
	}
	if s.tx != nil && s.tx.state.sending {
		panic(&RefusedMethodError{Method: "ReadSnapshot.Release while sending"})
	}
	tx, conn := s.tx, s.conn
	s.tx, s.conn = nil, nil
	defer s.release()
	defer conn.Release()
	if tx == nil || tx.closed {
		return
	}
	if pg := conn.Conn().PgConn(); pg.IsClosed() || pg.TxStatus() == 'I' {
		tx.state.end()
		return
	}
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.rollbackBound)
	defer cancel()
	_ = tx.Rollback(rollback)
}
