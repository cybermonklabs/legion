package store

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/poolguard"
)

// ReadSnapshot shares BEGIN and COMMIT round trips with its first and last batches. Where a request's
// viewer is resolved in the snapshot (WithTransactionViewerSource), the first batch takes a round trip of
// its own.
type ReadSnapshot struct {
	tx      *classedTx
	conn    *pgxpool.Conn
	release func()
}

// ReadSnapshot opens and runs first in one exchange, then releases its connection on Commit or Rollback.
// Every batch item is copied and judged before acquisition. A panic also releases the connection. On a
// request pool the snapshot carries its viewer and role, as BeginTx's transaction does.
func (p *Pool) ReadSnapshot(ctx context.Context, first *pgx.Batch) (*ReadSnapshot, error) {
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
	if err := target.conn.CheckContext(ctx, "ReadSnapshot"); err != nil {
		return nil, err
	}
	conn, err := checkedConn(ctx, target.pgxFor(ctx))
	if err != nil {
		return nil, err
	}
	snapshot, opened := &ReadSnapshot{conn: conn, release: poolguard.Hold(ctx)}, false
	defer func() {
		if !opened {
			snapshot.Rollback(ctx)
		}
	}()
	if err := snapshot.begin(ctx, first, classes, viewer, source); err != nil {
		return nil, err
	}
	opened = true
	return snapshot, nil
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

func (s *ReadSnapshot) begin(ctx context.Context, first *pgx.Batch, classes []Class, viewer *viewerSettings, source TransactionViewerSource) error {
	opening := &pgx.Batch{}
	opening.BeginTx(snapshotOptions)
	if viewer != nil {
		opening.QueuedQueries = append(opening.QueuedQueries, viewer.statement())
	}
	if viewer != nil && source == nil {
		opening.QueuedQueries = append(opening.QueuedQueries, observeViewedBatch(ctx, beginText(snapshotOptions))...)
	}
	if source == nil {
		opening.QueuedQueries = append(opening.QueuedQueries, AttemptFrom(ctx).faultedBatch(first).QueuedQueries...)
	}
	if err := refuseBatchMode(s.conn.Conn(), opening); err != nil {
		return err
	}
	state := newSnapshotState()
	state.runUnder(viewer)
	s.tx = newClassedTx(ctx, nil, state)
	if source == nil {
		state.recordBatch(first, classes)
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
	return err
}

var closedSnapshotTransaction = &classedTx{closed: true}

// Tx is the snapshot's transaction, for a helper that takes one. After the snapshot's end it answers
// ErrTxClosed. TransactionContext gives its caller the context of the viewer resolved in it.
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
	defer s.Rollback(ctx)
	if accesslog.ClientEnded(ctx) {
		return ctx.Err()
	}
	return s.tx.commitReadBatch(ctx, last)
}

// Rollback rolls back an open transaction and returns the connection, even if ctx is cancelled. Once the
// snapshot has ended it does nothing. An argument that calls Rollback while it is being encoded panics with
// RefusedMethodError.
func (s *ReadSnapshot) Rollback(ctx context.Context) {
	if s.conn == nil {
		return
	}
	if s.tx != nil && s.tx.state.sending {
		panic(&RefusedMethodError{Method: "ReadSnapshot.Rollback while sending"})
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
	rollbackBounded(ctx, tx)
}
