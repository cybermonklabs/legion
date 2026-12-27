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

// ReadSnapshot runs the callbacks of first before it returns, so its cleanup is set before the
// first of them can panic: a panic reaches the caller, and the connection goes back to the pool.
func (p *Pool) ReadSnapshot(ctx context.Context, first *pgx.Batch) (*ReadSnapshot, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	snapshot, opened := &ReadSnapshot{}, false
	defer func() {
		if !opened {
			snapshot.Rollback(ctx)
		}
	}()
	if readsInPoolTransaction(ctx) {
		tx, err := p.begin(ctx, readSnapshotOptions)
		if err != nil {
			return nil, err
		}
		snapshot.tx = tx
		if err := tx.SendBatch(ctx, first).Close(); err != nil {
			return nil, err
		}
		opened = true
		return snapshot, nil
	}
	conn, err := p.pgxFor(ctx).Acquire(ctx)
	if err != nil {
		return nil, err
	}
	snapshot.conn, snapshot.release = conn, poolguard.Hold(ctx)
	opening := &pgx.Batch{}
	opening.BeginTx(readSnapshotOptions)
	opening.QueuedQueries = append(opening.QueuedQueries, first.QueuedQueries...)
	results := conn.SendBatch(ctx, opening)
	snapshot.tx = results.Tx()
	if err := results.Close(); err != nil {
		return nil, err
	}
	opened = true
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
	s.tx, s.conn = nil, nil
	if conn == nil {
		if tx != nil {
			_ = tx.Rollback(ctx)
		}
		return
	}
	defer s.release()
	defer conn.Release()
	if pg := conn.Conn().PgConn(); tx == nil || pg.IsClosed() || pg.TxStatus() == 'I' {
		return
	}
	endRead(ctx, tx)
}
