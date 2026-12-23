package store

import (
	"context"
	"errors"
	"slices"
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

// Pipeline sends batch on tx and answers its first error, as the Close of tx.SendBatch does, in
// one pipeline under a cut too, where SendBatch sends a transaction's batch one statement at a
// time (cutBatchResults): no round trip falls between two of its statements, so a setting the
// batch makes takes effect as the next statement starts. Under a cut each statement that Bind
// changes is first prepared as a named statement of the connection, so the round trip and the
// parse of its description come before the batch, and pgx runs it by that name in the batch; once
// the batch has answered it is closed, since its text holds the cut and each cut would leave
// another prepared statement on the connection (boundArgs). The close is a protocol message, which
// a transaction a statement of the batch aborted still takes, and a failed prepare closes the
// statements prepared before it too. Each close has readRollbackTimeout of its own, on a context
// the caller's end does not end, so it is always sent; a send or receive that fails leaves a
// connection pgconn closes itself. One statement escapes that close: one whose
// prepare failed after Postgres had parsed it, at its description. pgx keeps the name it gave it to
// itself and closes it only at that connection's next Prepare, so that one statement outlives the
// batch until then. No statement of batch may carry a query mode among its arguments.
func Pipeline(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) error {
	if cut, atCut := tx.(*cutTx); atCut {
		return cut.pipeline(ctx, batch)
	}
	return tx.SendBatch(ctx, batch).Close()
}

func (t *cutTx) pipeline(ctx context.Context, batch *pgx.Batch) error {
	conn := t.Tx.Conn()
	var prepared []string
	defer func() {
		for _, sql := range prepared {
			_ = deallocateAtCut(ctx, conn, sql)
		}
	}()
	pipelined := &pgx.Batch{}
	for _, queued := range batch.QueuedQueries {
		bound, err := asof.Bind(queued.SQL, t.cut)
		if err != nil {
			return err
		}
		if bound != queued.SQL && !slices.Contains(prepared, bound) {
			if _, err := conn.Prepare(ctx, bound, bound); err != nil {
				return err
			}
			prepared = append(prepared, bound)
		}
		pipelined.Queue(bound, queued.Arguments...).Fn = queued.Fn
	}
	return t.Tx.SendBatch(ctx, pipelined).Close()
}

// deallocateAtCut closes the statement sql that a pipeline at a cut prepared on conn, on a context
// the end of ctx does not end, bounded by readRollbackTimeout, as endRead's rollback is.
func deallocateAtCut(ctx context.Context, conn *pgx.Conn, sql string) error {
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackTimeout)
	defer cancel()
	return conn.Deallocate(closing, sql)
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

func (b *cutBatchResults) Tx() pgx.Tx { return nil }

func failedRows(err error) pgx.Rows {
	rows, _ := pgx.FailedBatchResults(&pgx.Batch{}, err).Query()
	return rows
}

type RefusedAtCutError struct {
	Method string
	Cut    asof.Cut
}

func (e *RefusedAtCutError) Error() string {
	return "store: " + e.Method + " is refused under the cut " + e.Cut.String() +
		": a read at a cut sends only the statements that asof.Bind binds"
}
