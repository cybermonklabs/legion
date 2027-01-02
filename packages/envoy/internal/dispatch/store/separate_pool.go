package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SeparatePool is a pool that a Pool keeps apart from its shared one (Rooms, DocumentChecks, Compaction),
// for code that reads Snapshots there. Each statement is judged as one of the Pool is, no row gives its
// connection, and a connection that Acquire lends serves no judged statement again. It is outside the
// nested-acquire guard, as the pool itself is.
type SeparatePool struct{ pool *pgxpool.Pool }

// Config returns a copy of the separate pool's configuration.
func (s SeparatePool) Config() *pgxpool.Config { return s.pool.Config() }

// Stat returns the separate pool's current statistics.
func (s SeparatePool) Stat() *pgxpool.Stat { return s.pool.Stat() }

func (s SeparatePool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if _, err := admittedClass(sql, args); err != nil {
		return failedRows(err), err
	}
	sql, args = AttemptFrom(ctx).bareStatement(ctx, sql, args)
	return queryOn(ctx, s.pool, sql, args...)
}

func (s SeparatePool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if _, err := admittedClass(sql, args); err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	sql, args = AttemptFrom(ctx).bareStatement(ctx, sql, args)
	return queryRowOn(ctx, s.pool, sql, args...)
}

// Acquire lends a connection as Pool.Acquire does.
func (s SeparatePool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return lend(conn), nil
}

// AcquireJudged takes a connection for several statements, as Pool.AcquireJudged does.
func (s SeparatePool) AcquireJudged(ctx context.Context) (*JudgedConn, error) {
	conn, err := checkedConn(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	return &JudgedConn{conn: conn}, nil
}

// Begin opens a transaction for background work: it takes none of the steps that ctx carries for a request
// (WithBeforeCommit, WithBeforeRequestWriteCommit).
func (s SeparatePool) Begin(ctx context.Context) (pgx.Tx, error) {
	conn, err := checkedConn(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	return beginOn(ctx, conn, pgx.TxOptions{}, &transactionState{release: func() {}})
}

// Snapshot opens a Snapshot that may sit idle for idle, as AllowIdle allows it. That bound goes with the
// begin in one message, so it holds before the first statement and costs no round trip. With an idle of zero
// the session's own bound stays.
func (s SeparatePool) Snapshot(ctx context.Context, idle time.Duration) (pgx.Tx, error) {
	options := BeginOptions{TxOptions: snapshotOptions}
	if idle != 0 {
		options.Settings = AllowIdleSetting(idle)
	}
	state := newSnapshotState()
	class, err := state.admittedSettings(options.Settings)
	if err != nil {
		return nil, err
	}
	conn, err := checkedConn(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	tx, err := beginOn(ctx, conn, options.begins(nil), state)
	if err != nil {
		return nil, err
	}
	state.record(options.Settings, class)
	return tx, nil
}
