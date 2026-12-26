package store

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/poolguard"
)

var readSnapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// Historical reads and contexts with commit hooks need the pool's transaction wrapper
// for statement binding and hook execution; ordinary reads can share BEGIN and COMMIT
// round trips with their dependent statements.
type ReadSnapshot struct {
	tx      pgx.Tx
	conn    *pgxpool.Conn
	release func()
}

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
	conn, err := p.pgxFor(ctx).Acquire(ctx)
	if err != nil {
		return nil, err
	}
	release := poolguard.Hold(ctx)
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

func readsInPoolTransaction(ctx context.Context) bool {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return true
	}
	return beforeCommitOf(ctx) != nil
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

// Cancellation must not return an open transaction to the pool. pgx closes a connection
// when bounded rollback fails, so releasing it cannot make that transaction reusable.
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
