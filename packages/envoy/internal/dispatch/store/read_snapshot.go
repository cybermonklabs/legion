package store

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

var readSnapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// ReadSnapshot is a read-only transaction that shares the round trips of its BEGIN and COMMIT with
// its first and last statements. On a request pool those two take trips of their own, since the
// viewer of the snapshot is resolved and installed between BEGIN and the first statement.
type ReadSnapshot struct {
	tx      pgx.Tx
	conn    *pgxpool.Conn
	release func()
}

// ReadSnapshot opens a snapshot on a connection no decorator sees, so it is refused where
// Conn.CheckContext refuses one, and it takes no BeforeCommit step, as Conn.BeginRead takes none.
// It runs the callbacks of first before it returns, so its cleanup is set before the first of them
// can panic: a panic reaches the caller, and the connection goes back to the pool.
// On a request pool it opens through the decorators as BeginTx does, and sends first once the
// viewer is installed.
func (p *Pool) ReadSnapshot(ctx context.Context, first *pgx.Batch) (*ReadSnapshot, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if p.IsRequest() {
		if carried, _ := ctx.Value(scopeKey{}).(*scope); carried != nil && carried.system {
			return p.request.system.ReadSnapshot(ctx, first)
		}
		return p.requestReadSnapshot(ctx, first)
	}
	if err := p.conn.CheckContext(ctx, "ReadSnapshot"); err != nil {
		return nil, err
	}
	conn, err := p.pgxFor(ctx).Acquire(ctx)
	if err != nil {
		return nil, err
	}
	snapshot, opened := &ReadSnapshot{conn: conn, release: poolguard.Hold(ctx)}, false
	defer func() {
		if !opened {
			snapshot.Rollback(ctx)
		}
	}()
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

func (p *Pool) requestReadSnapshot(ctx context.Context, first *pgx.Batch) (*ReadSnapshot, error) {
	tx, err := p.conn.BeginTx(WithoutBeforeCommit(ctx), readSnapshotOptions)
	if err != nil {
		return nil, err
	}
	snapshot, opened := &ReadSnapshot{tx: tx}, false
	defer func() {
		if !opened {
			snapshot.Rollback(ctx)
		}
	}()
	if first.Len() > 0 {
		if err := tx.SendBatch(ctx, first).Close(); err != nil {
			return nil, err
		}
	}
	opened = true
	return snapshot, nil
}

// Tx is the snapshot's transaction, for a helper that takes one, and nil once the snapshot ended.
// TransactionContext answers it the viewer that a request pool resolved in the snapshot.
func (s *ReadSnapshot) Tx() pgx.Tx { return s.tx }

func (s *ReadSnapshot) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if s.tx == nil {
		return nil, pgx.ErrTxClosed
	}
	return s.tx.Query(ctx, sql, args...)
}

func (s *ReadSnapshot) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if s.tx == nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, pgx.ErrTxClosed).QueryRow()
	}
	return s.tx.QueryRow(ctx, sql, args...)
}

func (s *ReadSnapshot) Commit(ctx context.Context, last *pgx.Batch) error {
	if s.tx == nil {
		return pgx.ErrTxClosed
	}
	defer s.Rollback(ctx)
	if accesslog.ClientEnded(ctx) {
		return ctx.Err()
	}
	if last.Len() > 0 && s.conn != nil {
		closing := &pgx.Batch{QueuedQueries: slices.Clone(last.QueuedQueries)}
		closing.Queue("commit")
		return s.tx.SendBatch(ctx, closing).Close()
	}
	if last.Len() > 0 {
		if err := s.tx.SendBatch(ctx, last).Close(); err != nil {
			return err
		}
	}
	return Commit(ctx, s.tx)
}

// Cancellation must not return an open transaction to the pool. pgx closes a connection
// when bounded rollback fails, so releasing it cannot make that transaction reusable.
func (s *ReadSnapshot) Rollback(ctx context.Context) {
	tx, conn := s.tx, s.conn
	s.tx, s.conn = nil, nil
	if conn == nil {
		if tx != nil {
			rollbackBounded(ctx, tx)
		}
		return
	}
	defer s.release()
	defer conn.Release()
	if pg := conn.Conn().PgConn(); tx == nil || pg.IsClosed() || pg.TxStatus() == 'I' {
		return
	}
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), AbortedStatementBound)
	defer cancel()
	_ = tx.Rollback(rollback)
}
