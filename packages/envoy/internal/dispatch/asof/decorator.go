package asof

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Decorate is inner under the cut decorator, which a pool is opened with (store.WithDecorator,
// store.NewPool). Under a context that carries no cut (CutFrom), each call goes to inner as the
// caller made it. Under a cut, the decorator binds each statement that it sends to the cut (Bind)
// before it sends it: a statement of Query, QueryRow, Exec, SendBatch or SendBatchInOneTrip, and
// each statement of a transaction that BeginTx opens and of its savepoints (cutTx). Each of them
// runs in a read-only transaction, so the database refuses a write that Bind cannot see, such as a
// read that calls nextval. A statement that Bind refuses is not sent, and the call returns the refusal. The
// statement is bound before its transaction begins, so a refused text sends nothing, and once more with its
// reader's rules in the transaction of a request, unless it runs for an owner's rule (store.OwnerSwitch). The
// decorator refuses each connection the pool would hand out and a copy (CheckContext).
func Decorate(inner store.Conn) store.Conn { return decorator{inner: inner} }

type decorator struct {
	inner store.Conn
}

func (d decorator) CheckContext(ctx context.Context, method string) error {
	if cut, ok := CutFrom(ctx); ok {
		return &RefusedAtCutError{Method: method, Cut: cut}
	}
	return d.inner.CheckContext(ctx, method)
}

func (d decorator) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	cut, ok := CutFrom(ctx)
	if !ok {
		return d.inner.Query(ctx, sql, args...)
	}
	tx, bound, err := beginBound(ctx, d.inner, func(tx pgx.Tx) (string, error) { return bindOn(tx, sql, cut) })
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, bound, boundArgs(sql, bound, args)...)
	if err != nil {
		store.RollbackDetached(ctx, tx)
		return nil, err
	}
	return &cutRows{Rows: rows, ctx: ctx, tx: tx}, nil
}

func (d decorator) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	cut, ok := CutFrom(ctx)
	if !ok {
		return d.inner.QueryRow(ctx, sql, args...)
	}
	tx, bound, err := beginBound(ctx, d.inner, func(tx pgx.Tx) (string, error) { return bindOn(tx, sql, cut) })
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return cutRow{ctx: ctx, row: tx.QueryRow(ctx, bound, boundArgs(sql, bound, args)...), tx: tx}
}

func (d decorator) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	cut, ok := CutFrom(ctx)
	if !ok {
		return d.inner.Exec(ctx, sql, args...)
	}
	tx, bound, err := beginBound(ctx, d.inner, func(tx pgx.Tx) (string, error) { return bindOn(tx, sql, cut) })
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer store.RollbackDetached(ctx, tx)
	return tx.Exec(ctx, bound, boundArgs(sql, bound, args)...)
}

func (d decorator) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	cut, ok := CutFrom(ctx)
	if !ok || batch.Len() == 0 {
		return d.inner.SendBatch(ctx, batch)
	}
	tx, statements, err := beginBound(ctx, d.inner, func(tx pgx.Tx) ([]cutStatement, error) { return bindBatch(tx, batch, cut) })
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	return &cutBatchResults{ctx: ctx, tx: tx, statements: statements, own: true}
}

func beginBound[T any](ctx context.Context, inner store.Conn, bindFor func(tx pgx.Tx) (T, error)) (pgx.Tx, T, error) {
	bound, err := bindFor(nil)
	if err != nil {
		return nil, bound, err
	}
	tx, err := inner.BeginRead(ctx)
	if err != nil || !store.RunsAsRequest(tx) {
		return tx, bound, err
	}
	if bound, err = bindFor(tx); err != nil {
		store.RollbackDetached(ctx, tx)
		return nil, bound, err
	}
	return tx, bound, nil
}

func bindOn(tx pgx.Tx, sql string, cut Cut) (string, error) {
	return bind(sql, cut, store.RunsAsRequest(tx))
}

func (d decorator) BeginTx(ctx context.Context, options store.BeginOptions) (pgx.Tx, error) {
	cut, ok := CutFrom(ctx)
	if !ok {
		return d.inner.BeginTx(ctx, options)
	}
	if options.BeginQuery != "" {
		return nil, &RefusedAtCutError{Method: "BeginTx with BeginQuery", Cut: cut}
	}
	if options.Import != "" {
		return nil, &RefusedAtCutError{Method: "ImportSnapshot", Cut: cut}
	}
	if options.Settings != "" {
		return nil, &RefusedAtCutError{Method: "BeginSet", Cut: cut}
	}
	options.AccessMode, options.Past = pgx.ReadOnly, true
	tx, err := d.inner.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &cutTx{Tx: tx, cut: cut}, nil
}

func (d decorator) BeginRead(ctx context.Context) (pgx.Tx, error) {
	return d.inner.BeginRead(ctx)
}

func boundArgs(sql, bound string, args []any) []any {
	if bound == sql {
		return args
	}
	return append([]any{pgx.QueryExecModeCacheDescribe}, args...)
}

type cutRows struct {
	pgx.Rows
	ctx context.Context
	tx  pgx.Tx
}

func (r *cutRows) Close() {
	defer store.RollbackDetached(r.ctx, r.tx)
	r.Rows.Close()
}

func (r *cutRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	store.RollbackDetached(r.ctx, r.tx)
	return false
}

func (r *cutRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		store.RollbackDetached(r.ctx, r.tx)
	}
	return err
}

func (r *cutRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		store.RollbackDetached(r.ctx, r.tx)
	}
	return values, err
}

type cutRow struct {
	ctx context.Context
	row pgx.Row
	tx  pgx.Tx
}

func (r cutRow) Scan(dest ...any) error {
	defer store.RollbackDetached(r.ctx, r.tx)
	return r.row.Scan(dest...)
}

type cutTx struct {
	pgx.Tx
	cut Cut
}

// At gives back tx at the cut: it binds to cut each statement that is sent through it, as a transaction that
// is opened under a cut does. A statement sent on tx itself stays at the present, so one snapshot can hold
// both. tx must be read-only.
func At(tx pgx.Tx, cut Cut) pgx.Tx { return &cutTx{Tx: tx, cut: cut} }

func (t *cutTx) Unwrapped() pgx.Tx { return t.Tx }

func (t *cutTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &cutTx{Tx: savepoint, cut: t.cut}, nil
}

func (t *cutTx) RollbackAndRelease(ctx context.Context) error {
	return store.RollbackAndRelease(ctx, t.Tx)
}

func (t *cutTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	bound, err := bindOn(t.Tx, sql, t.cut)
	if err != nil {
		return nil, err
	}
	return t.Tx.Query(ctx, bound, boundArgs(sql, bound, args)...)
}

func (t *cutTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	bound, err := bindOn(t.Tx, sql, t.cut)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return t.Tx.QueryRow(ctx, bound, boundArgs(sql, bound, args)...)
}

func (t *cutTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	bound, err := bindOn(t.Tx, sql, t.cut)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.Tx.Exec(ctx, bound, boundArgs(sql, bound, args)...)
}

func (t *cutTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	statements, err := bindBatch(t.Tx, batch, t.cut)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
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

func bindBatch(tx pgx.Tx, batch *pgx.Batch, cut Cut) ([]cutStatement, error) {
	statements := make([]cutStatement, 0, len(batch.QueuedQueries))
	err := bindEach(tx, batch, cut, func(queued *pgx.QueuedQuery, bound string) {
		statements = append(statements, cutStatement{sql: bound, args: boundArgs(queued.SQL, bound, queued.Arguments), fn: queued.Fn})
	})
	return statements, err
}

func bindEach(tx pgx.Tx, batch *pgx.Batch, cut Cut, take func(queued *pgx.QueuedQuery, bound string)) error {
	asRequest, asOwner := store.RunsAsRequest(tx), false
	for _, queued := range batch.QueuedQueries {
		if begins, found := store.OwnerSwitch(queued.SQL); found {
			asOwner = begins
		}
		bound, err := bind(queued.SQL, cut, asRequest && !asOwner)
		if err != nil {
			return err
		}
		take(queued, bound)
	}
	return nil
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
		store.RollbackDetached(b.ctx, b.tx)
	}
	return b.err
}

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

// RefusedAtCutError is a method that a read at a cut cannot use, refused before anything is sent.
// The pool's methods that hand out a connection or copy are refused (decorator.CheckContext), and
// so are ReadSnapshot, TakeReadSnapshot, ImportSnapshot, ImportSnapshotWithin, ImportSnapshotAtOnce,
// a BeginSet with settings (a BeginSet with none opens the cut's read-only transaction, as Begin
// does), and a transaction whose begin query the caller writes (pgx.TxOptions.BeginQuery), because
// that query sets its own access mode, and the decorator opens each transaction under a cut
// read-only. A one-trip batch under a cut is refused on a transaction opened with none, which reads
// the present. A transaction opened under a cut refuses its CopyFrom, Prepare, LargeObjects and Conn
// for the same reasons; LargeObjects and Conn return no error, so they panic with this error.
type RefusedAtCutError struct {
	Method string
	Cut    Cut
}

func (e *RefusedAtCutError) Error() string {
	return "asof: " + e.Method + " is refused under the cut " + e.Cut.String() +
		": a read at a cut sends only the statements that Bind binds"
}
