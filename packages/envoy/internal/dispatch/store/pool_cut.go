package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/poolguard"
)

var readAtCut = pgx.TxOptions{AccessMode: pgx.ReadOnly}

func boundArgs(sql, bound string, args []any) []any {
	if bound == sql {
		return args
	}
	return append([]any{pgx.QueryExecModeCacheDescribe}, args...)
}

func refuseAtCut(ctx context.Context, method string) error {
	if cut, ok := asof.CutFrom(ctx); ok {
		return &RefusedAtCutError{Method: method, Cut: cut}
	}
	return nil
}

func (p *Pool) queryAtCut(ctx context.Context, cut asof.Cut, sql string, args []any) (pgx.Rows, error) {
	bound, err := asof.Bind(sql, cut)
	if err != nil {
		return nil, err
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, bound, boundArgs(sql, bound, args)...)
	if err != nil {
		endRead(ctx, tx)
		return nil, err
	}
	release := poolguard.Hold(ctx)
	return &trackedRows{Rows: rows, release: func() {
		endRead(ctx, tx)
		release()
	}}, nil
}

func (p *Pool) queryRowAtCut(ctx context.Context, cut asof.Cut, sql string, args []any) pgx.Row {
	bound, err := asof.Bind(sql, cut)
	if err != nil {
		return errRow{err: err}
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return errRow{err: err}
	}
	return cutRow{ctx: ctx, row: tx.QueryRow(ctx, bound, boundArgs(sql, bound, args)...), tx: tx}
}

func (p *Pool) execAtCut(ctx context.Context, cut asof.Cut, sql string, args []any) (pgconn.CommandTag, error) {
	bound, err := asof.Bind(sql, cut)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer endRead(ctx, tx)
	return tx.Exec(ctx, bound, boundArgs(sql, bound, args)...)
}

func (p *Pool) sendBatchAtCut(ctx context.Context, cut asof.Cut, batch *pgx.Batch) pgx.BatchResults {
	if batch.Len() == 0 {
		return p.pool.SendBatch(ctx, batch)
	}
	statements, err := bindBatch(batch, cut)
	if err != nil {
		return errBatchResults{err: err}
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return errBatchResults{err: err}
	}
	return &cutBatchResults{ctx: ctx, tx: tx, statements: statements, own: true}
}

const readRollbackTimeout = time.Second

func endRead(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackTimeout)
	defer cancel()
	_ = tx.Rollback(rollback)
}

type cutRow struct {
	ctx context.Context
	row pgx.Row
	tx  pgx.Tx
}

func (r cutRow) Scan(dest ...any) error {
	defer endRead(r.ctx, r.tx)
	return r.row.Scan(dest...)
}

type cutTx struct {
	pgx.Tx
	cut asof.Cut
}

func (t *cutTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &cutTx{Tx: savepoint, cut: t.cut}, nil
}

func (t *cutTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	bound, err := asof.Bind(sql, t.cut)
	if err != nil {
		return nil, err
	}
	return t.Tx.Query(ctx, bound, boundArgs(sql, bound, args)...)
}

func (t *cutTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	bound, err := asof.Bind(sql, t.cut)
	if err != nil {
		return errRow{err: err}
	}
	return t.Tx.QueryRow(ctx, bound, boundArgs(sql, bound, args)...)
}

func (t *cutTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	bound, err := asof.Bind(sql, t.cut)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.Tx.Exec(ctx, bound, boundArgs(sql, bound, args)...)
}

func (t *cutTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	statements, err := bindBatch(batch, t.cut)
	if err != nil {
		return errBatchResults{err: err}
	}
	return &cutBatchResults{ctx: ctx, tx: t.Tx, statements: statements}
}

func (t *cutTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, &RefusedAtCutError{Method: "Tx.CopyFrom", Cut: t.cut}
}

func (t *cutTx) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return nil, &RefusedAtCutError{Method: "Tx.Prepare", Cut: t.cut}
}

func (t *cutTx) LargeObjects() pgx.LargeObjects {
	panic(&RefusedAtCutError{Method: "Tx.LargeObjects", Cut: t.cut})
}

func (t *cutTx) Conn() *pgx.Conn {
	panic(&RefusedAtCutError{Method: "Tx.Conn", Cut: t.cut})
}

type cutStatement struct {
	sql  string
	args []any
	fn   func(pgx.BatchResults) error
}

func bindBatch(batch *pgx.Batch, cut asof.Cut) ([]cutStatement, error) {
	statements := make([]cutStatement, len(batch.QueuedQueries))
	for index, queued := range batch.QueuedQueries {
		bound, err := asof.Bind(queued.SQL, cut)
		if err != nil {
			return nil, err
		}
		statements[index] = cutStatement{sql: bound, args: boundArgs(queued.SQL, bound, queued.Arguments), fn: queued.Fn}
	}
	return statements, nil
}

type cutBatchResults struct {
	ctx        context.Context
	tx         pgx.Tx
	statements []cutStatement
	own        bool
	next       int
	rows       pgx.Rows
	err        error
	closed     bool
}

func (b *cutBatchResults) statement() (cutStatement, error) {
	if b.err != nil {
		return cutStatement{}, b.err
	}
	if b.closed {
		return cutStatement{}, errors.New("batch already closed")
	}
	if b.rows != nil {
		b.rows.Close()
		b.err = b.rows.Err()
		b.rows = nil
		if b.err != nil {
			return cutStatement{}, b.err
		}
	}
	if b.next == len(b.statements) {
		return cutStatement{}, errors.New("no more results in batch")
	}
	statement := b.statements[b.next]
	b.next++
	return statement, nil
}

func (b *cutBatchResults) Exec() (pgconn.CommandTag, error) {
	statement, err := b.statement()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := b.tx.Exec(b.ctx, statement.sql, statement.args...)
	if err != nil {
		b.err = err
	}
	return tag, err
}

func (b *cutBatchResults) Query() (pgx.Rows, error) {
	statement, err := b.statement()
	if err != nil {
		return failedRows(err), err
	}
	rows, err := b.tx.Query(b.ctx, statement.sql, statement.args...)
	if err != nil {
		b.err = err
		return failedRows(err), err
	}
	b.rows = rows
	return rows, nil
}

func (b *cutBatchResults) QueryRow() pgx.Row {
	rows, _ := b.Query()
	return batchRow{rows: rows}
}

func (b *cutBatchResults) Close() error {
	if b.closed {
		return b.err
	}
	for b.err == nil && b.next < len(b.statements) {
		if fn := b.statements[b.next].fn; fn != nil {
			if err := fn(b); err != nil {
				b.err = err
			}
		} else {
			_, _ = b.Exec()
		}
	}
	if b.rows != nil {
		b.rows.Close()
		if b.err == nil {
			b.err = b.rows.Err()
		}
		b.rows = nil
	}
	b.closed = true
	if b.own {
		endRead(b.ctx, b.tx)
	}
	return b.err
}

// Tx is nil: a batch under a cut begins no transaction of its own (bindBatch).
func (b *cutBatchResults) Tx() pgx.Tx { return nil }

func failedRows(err error) pgx.Rows {
	rows, _ := pgx.FailedBatchResults(&pgx.Batch{}, err).Query()
	return rows
}

// RefusedAtCutError is a method that a read at a cut cannot use. The pool refuses it under a
// context that carries a cut (asof.WithCut), before it sends anything. The pool refuses Acquire,
// AcquireFunc, Listener, Dedicated and CopyFrom: a connection that the pool hands out sends
// statements that nothing binds, and a copy writes. It refuses a transaction whose begin query the
// caller writes (pgx.TxOptions.BeginQuery), because that query sets its own access mode, and the
// pool opens each transaction under a cut read-only. A transaction opened under a cut refuses its
// CopyFrom, Prepare, LargeObjects and Conn for the same reasons; LargeObjects and Conn return no
// error, so they panic with this error.
type RefusedAtCutError struct {
	Method string
	Cut    asof.Cut
}

func (e *RefusedAtCutError) Error() string {
	return "store: " + e.Method + " is refused under the cut " + e.Cut.String() +
		": a read at a cut sends only the statements that asof.Bind binds"
}
