package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

const snapshotRollbackTimeout = time.Second

// ReadSnapshot is a Snapshot that shares the round trips of its BEGIN and COMMIT with its
// first and last statements. Its batches and rows have the same refusals as a Snapshot's.
type ReadSnapshot struct {
	tx            *classedTx
	conn          *pgxpool.Conn
	release       func()
	rollbackBound time.Duration
}

// ReadSnapshot opens a Snapshot and runs first in the same exchange. It is refused where
// Conn.CheckContext refuses an undecorated connection. Every item is judged before the send.
// A callback's panic reaches the caller after the connection has been released.
func (p *Pool) ReadSnapshot(ctx context.Context, first *pgx.Batch) (*ReadSnapshot, error) {
	return p.ReadSnapshotWithRollbackBound(ctx, first, snapshotRollbackTimeout)
}

// ReadSnapshotWithRollbackBound opens a ReadSnapshot with its own bound for cancellation-safe cleanup.
func (p *Pool) ReadSnapshotWithRollbackBound(ctx context.Context, first *pgx.Batch, rollbackBound time.Duration) (*ReadSnapshot, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if err := p.conn.CheckContext(ctx, "ReadSnapshot"); err != nil {
		return nil, err
	}
	state := newSnapshotState()
	if err := state.admitBatch(first); err != nil {
		return nil, err
	}
	conn, err := checkedConn(ctx, p.pgxFor(ctx))
	if err != nil {
		return nil, err
	}
	snapshot, opened := &ReadSnapshot{conn: conn, release: poolguard.Hold(ctx), rollbackBound: rollbackBound}, false
	defer func() {
		if !opened {
			snapshot.Rollback(ctx)
		}
	}()
	opening := &pgx.Batch{}
	opening.BeginTx(snapshotOptions)
	attempt := AttemptFrom(ctx)
	opening.QueuedQueries = append(opening.QueuedQueries, attempt.batch(attempt.faultedBatch(first)).QueuedQueries...)
	if err := refuseBatchMode(conn.Conn(), opening); err != nil {
		return nil, err
	}
	state.sending = true
	defer state.sent()
	results := conn.SendBatch(ctx, opening)
	if tx := results.Tx(); tx != nil {
		snapshot.tx = newClassedTx(ctx, tx, state)
		for _, item := range first.QueuedQueries {
			state.record(item.SQL, Read)
		}
	}
	if err := results.Close(); err != nil {
		attempt.refused(err, AtBatchItem)
		return nil, err
	}
	opened = true
	return snapshot, nil
}

func (s *transactionState) admitBatch(batch *pgx.Batch) error {
	if err := refuseBatchBegin(batch); err != nil {
		return err
	}
	for _, item := range batch.QueuedQueries {
		if _, err := s.admittedClass(item.SQL, item.Arguments); err != nil {
			return err
		}
	}
	return nil
}

func (s *ReadSnapshot) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if s.tx == nil {
		return nil, pgx.ErrTxClosed
	}
	return s.tx.Query(ctx, sql, args...)
}

func (s *ReadSnapshot) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if s.tx == nil {
		return errRow{err: pgx.ErrTxClosed}
	}
	return s.tx.QueryRow(ctx, sql, args...)
}

// SendBatch runs a middle batch without ending the Snapshot.
func (s *ReadSnapshot) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if s.tx == nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, pgx.ErrTxClosed)
	}
	return s.tx.SendBatch(ctx, batch)
}

// Transaction returns the Snapshot's classed transaction for a read that takes pgx.Tx.
func (s *ReadSnapshot) Transaction() pgx.Tx { return s.tx }

func (s *ReadSnapshot) Commit(ctx context.Context, last *pgx.Batch) error {
	if s.tx == nil {
		return pgx.ErrTxClosed
	}
	defer s.Rollback(ctx)
	if last.Len() == 0 {
		return s.tx.Commit(ctx)
	}
	closing, err := s.tx.recordBatch(last, false)
	if err != nil {
		return err
	}
	defer s.tx.state.sent()
	closing.Queue("commit")
	err = s.tx.inner.SendBatch(ctx, closing).Close()
	s.tx.state.committed(err, false)
	return err
}

func (s *ReadSnapshot) Rollback(ctx context.Context) {
	tx, conn := s.tx, s.conn
	s.tx, s.conn = nil, nil
	if conn == nil {
		return
	}
	defer s.release()
	defer conn.Release()
	if pg := conn.Conn().PgConn(); tx == nil || pg.IsClosed() || pg.TxStatus() == 'I' {
		if tx != nil {
			tx.closed = true
		}
		return
	}
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.rollbackBound)
	defer cancel()
	_ = tx.Rollback(rollback)
}
