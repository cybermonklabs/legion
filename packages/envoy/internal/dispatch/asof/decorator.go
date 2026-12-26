package asof

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WithCutDecorator is the pool option that composes the cut decorator (Decorate) over a pool's
// Conn (store.Open, store.NewPool), reading which history fills are done from histories. The
// server opens the pool it serves from with it (cmd/dispatch), so each handler that reads at a cut,
// and each callee it hands the pool to, reads through the decorator. A package whose tests read at
// a cut opens their stores with it (storetest.SetDefaultPoolOptions).
func WithCutDecorator(histories *store.HistoryGate) store.PoolOption {
	return store.WithDecorator(func(inner store.Conn) store.Conn { return Decorate(inner, histories) })
}

// Decorate is inner under the cut decorator. Under a context that carries no cut (CutFrom), each
// call goes to inner as the caller made it. Under a cut, the decorator binds each statement that it
// sends to the cut (BindWith) before it sends it: a statement of Query, QueryRow, Exec or SendBatch,
// and each statement of a transaction that Begin or BeginTx opens and of its savepoints (cutTx).
// Each of them runs in a read-only transaction, so the database refuses a write that Bind cannot
// see, such as a read that calls nextval. A statement that Bind refuses is not sent, and the call
// returns the refusal. The decorator refuses each connection that it hands out (Acquire,
// AcquireFunc) and a copy (CopyFrom) with a *RefusedAtCutError, takes no idle connection
// (AcquireAllIdle), and refuses the connections dialled beside a store.Pool, store.Hijack's and
// store.Dedicated's, before they are dialled (CheckContext). The pool runs its nested-acquire guard
// before it calls the decorator, so a caller that holds a connection is refused that way first.
//
// It binds each entity with a typed history by the set of fills that histories holds
// (decorator.done), read once for each statement of Query, QueryRow or Exec and each batch, and
// once for a transaction, at its begin: every statement of the transaction and of its savepoints
// binds with that set (cutTx), even after the gate grows. A repeatable-read transaction whose
// snapshot came before the last range of a fill committed misses that range's rows, and a fill
// marks the gate only after that commit, so a set read at the begin, before any statement takes
// the snapshot, holds no fill whose rows the snapshot can miss. A nil histories holds no fill:
// every entity reads its payload derivation.
func Decorate(inner store.Conn, histories *store.HistoryGate) store.Conn {
	return decorator{inner: inner, histories: histories}
}

type decorator struct {
	inner     store.Conn
	histories *store.HistoryGate
}

var ControlEarly store.HistoryDone

func (d decorator) done() store.HistoryDone {
	if d.histories == nil {
		return ControlEarly
	}
	return d.histories.Done() | ControlEarly
}

// CheckContext refuses method under a context that carries a cut, and answers nil under one that
// carries none. The decorator asks it before it hands out a connection or copies, and
// store.Hijack and store.Dedicated ask it, through the pool, before they dial a connection of their
// own, which sends what its caller writes, through no decorator.
func (d decorator) CheckContext(ctx context.Context, method string) error {
	if cut, ok := CutFrom(ctx); ok {
		return &RefusedAtCutError{Method: method, Cut: cut}
	}
	return nil
}

// Query is sql bound to the cut, in a read-only transaction of its own. The rows hold the
// transaction's connection until they close, as at the present, and the pool marks the caller as
// holding it until then, around these rows (store.Pool.Query). Their close ends the transaction
// (cutRows), before the pool's mark clears.
func (d decorator) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	cut, ok := CutFrom(ctx)
	if !ok {
		return d.inner.Query(ctx, sql, args...)
	}
	bound, err := BindWith(sql, cut, d.done())
	if err != nil {
		return nil, err
	}
	tx, err := d.inner.BeginRead(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, bound, boundArgs(sql, bound, args)...)
	if err != nil {
		endRead(ctx, tx)
		return nil, err
	}
	return &cutRows{Rows: rows, ctx: ctx, tx: tx}, nil
}

// QueryRow is sql bound to the cut, in a read-only transaction of its own, which the row's Scan
// ends (cutRow).
func (d decorator) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	cut, ok := CutFrom(ctx)
	if !ok {
		return d.inner.QueryRow(ctx, sql, args...)
	}
	bound, err := BindWith(sql, cut, d.done())
	if err != nil {
		return errRow{err: err}
	}
	tx, err := d.inner.BeginRead(ctx)
	if err != nil {
		return errRow{err: err}
	}
	return cutRow{ctx: ctx, row: tx.QueryRow(ctx, bound, boundArgs(sql, bound, args)...), tx: tx}
}

// Exec is sql bound to the cut, in a read-only transaction of its own.
func (d decorator) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	cut, ok := CutFrom(ctx)
	if !ok {
		return d.inner.Exec(ctx, sql, args...)
	}
	bound, err := BindWith(sql, cut, d.done())
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tx, err := d.inner.BeginRead(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer endRead(ctx, tx)
	return tx.Exec(ctx, bound, boundArgs(sql, bound, args)...)
}

// SendBatch is each statement of batch bound to the cut, sent one at a time in a read-only
// transaction of its own, which Close ends (cutBatchResults). An empty batch sends nothing, so it
// goes to inner as it is and opens no transaction.
func (d decorator) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	cut, ok := CutFrom(ctx)
	if !ok || batch.Len() == 0 {
		return d.inner.SendBatch(ctx, batch)
	}
	statements, err := bindBatch(batch, cut, d.done())
	if err != nil {
		return errBatchResults{err: err}
	}
	tx, err := d.inner.BeginRead(ctx)
	if err != nil {
		return errBatchResults{err: err}
	}
	return &cutBatchResults{ctx: ctx, tx: tx, statements: statements, own: true}
}

// Begin is BeginTx with no options.
func (d decorator) Begin(ctx context.Context) (pgx.Tx, error) {
	if _, ok := CutFrom(ctx); !ok {
		return d.inner.Begin(ctx)
	}
	return d.BeginTx(ctx, pgx.TxOptions{})
}

// BeginTx under a cut opens a read-only transaction, whatever access mode options name, that binds
// its statements to the cut with the set of history fills done that the gate holds at its begin
// (cutTx). inner opens it, and tracks it as it tracks any transaction, so the cutTx wraps what
// inner hands back: the caller's hold mark and BeforeCommit step stay inner's, and the step is
// given the transaction inner opened, whose Conn it may use. A begin query that options name
// (pgx.TxOptions.BeginQuery) sets its own access mode, so under a cut the decorator refuses it.
func (d decorator) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	cut, ok := CutFrom(ctx)
	if !ok {
		return d.inner.BeginTx(ctx, options)
	}
	if options.BeginQuery != "" {
		return nil, &RefusedAtCutError{Method: "BeginTx with BeginQuery", Cut: cut}
	}
	histories := d.done()
	options.AccessMode = pgx.ReadOnly
	tx, err := d.inner.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &cutTx{Tx: tx, cut: cut, histories: histories}, nil
}

// BeginRead is inner's: the decorator binds what it sends in the transaction itself.
func (d decorator) BeginRead(ctx context.Context) (pgx.Tx, error) {
	return d.inner.BeginRead(ctx)
}

func (d decorator) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if err := d.CheckContext(ctx, "Acquire"); err != nil {
		return nil, err
	}
	return d.inner.Acquire(ctx)
}

func (d decorator) AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error {
	if err := d.CheckContext(ctx, "AcquireFunc"); err != nil {
		return err
	}
	return d.inner.AcquireFunc(ctx, fn)
}

// AcquireAllIdle takes no connection under a cut, as Acquire is refused one.
func (d decorator) AcquireAllIdle(ctx context.Context) []*pgxpool.Conn {
	if _, ok := CutFrom(ctx); ok {
		return nil
	}
	return d.inner.AcquireAllIdle(ctx)
}

func (d decorator) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	if err := d.CheckContext(ctx, "CopyFrom"); err != nil {
		return 0, err
	}
	return d.inner.CopyFrom(ctx, table, columns, source)
}

func (d decorator) Config() *pgxpool.Config { return d.inner.Config() }

func (d decorator) Stat() *pgxpool.Stat { return d.inner.Stat() }

func (d decorator) Close() { d.inner.Close() }

func boundArgs(sql, bound string, args []any) []any {
	if bound == sql {
		return args
	}
	return append([]any{pgx.QueryExecModeCacheDescribe}, args...)
}

const readRollbackTimeout = time.Second

func endRead(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackTimeout)
	defer cancel()
	_ = tx.Rollback(rollback)
}

type cutRows struct {
	pgx.Rows
	ctx context.Context
	tx  pgx.Tx
}

func (r *cutRows) Close() {
	r.Rows.Close()
	endRead(r.ctx, r.tx)
}

func (r *cutRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	endRead(r.ctx, r.tx)
	return false
}

func (r *cutRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		endRead(r.ctx, r.tx)
	}
	return err
}

func (r *cutRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		endRead(r.ctx, r.tx)
	}
	return values, err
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
	cut       Cut
	histories store.HistoryDone
}

func (t *cutTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &cutTx{Tx: savepoint, cut: t.cut, histories: t.histories}, nil
}

func (t *cutTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	bound, err := BindWith(sql, t.cut, t.histories)
	if err != nil {
		return nil, err
	}
	return t.Tx.Query(ctx, bound, boundArgs(sql, bound, args)...)
}

func (t *cutTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	bound, err := BindWith(sql, t.cut, t.histories)
	if err != nil {
		return errRow{err: err}
	}
	return t.Tx.QueryRow(ctx, bound, boundArgs(sql, bound, args)...)
}

func (t *cutTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	bound, err := BindWith(sql, t.cut, t.histories)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.Tx.Exec(ctx, bound, boundArgs(sql, bound, args)...)
}

func (t *cutTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	statements, err := bindBatch(batch, t.cut, t.histories)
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

func bindBatch(batch *pgx.Batch, cut Cut, histories store.HistoryDone) ([]cutStatement, error) {
	statements := make([]cutStatement, len(batch.QueuedQueries))
	for index, queued := range batch.QueuedQueries {
		bound, err := BindWith(queued.SQL, cut, histories)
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

type batchRow struct {
	rows pgx.Rows
}

func (r batchRow) Scan(dest ...any) error {
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}

func failedRows(err error) pgx.Rows {
	rows, _ := pgx.FailedBatchResults(&pgx.Batch{}, err).Query()
	return rows
}

type errRow struct {
	err error
}

func (r errRow) Scan(...any) error { return r.err }

type errBatchResults struct {
	err error
}

func (b errBatchResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, b.err }
func (b errBatchResults) Query() (pgx.Rows, error)         { return nil, b.err }
func (b errBatchResults) QueryRow() pgx.Row                { return errRow(b) }
func (b errBatchResults) Close() error                     { return b.err }
func (b errBatchResults) Tx() pgx.Tx                       { return nil }

// RefusedAtCutError is a method that a read at a cut cannot use. The cut decorator refuses it
// under a context that carries a cut (WithCut), before it sends anything. It refuses Acquire,
// AcquireFunc and CopyFrom, and store.Hijack and store.Dedicated are refused through it before
// they dial, under the methods Listener and Dedicated (decorator.CheckContext): a connection that
// the pool hands out or dials beside it sends statements that nothing binds, and a copy writes.
// It refuses a transaction whose begin query the caller writes (pgx.TxOptions.BeginQuery),
// because that query sets its own access mode, and the decorator opens each transaction under a
// cut read-only. A transaction opened under a cut refuses its CopyFrom,
// Prepare, LargeObjects and Conn for the same reasons; LargeObjects and Conn return no error, so
// they panic with this error.
type RefusedAtCutError struct {
	Method string
	Cut    Cut
}

func (e *RefusedAtCutError) Error() string {
	return "asof: " + e.Method + " is refused under the cut " + e.Cut.String() +
		": a read at a cut sends only the statements that Bind binds"
}
