package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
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

// cutRefusal retains the binder's refusal when the SQL boundary refuses the same command.
func cutRefusal(sql string, cut asof.Cut, err error) error {
	if _, control := err.(*TransactionControlError); control {
		if _, bindErr := asof.Bind(sql, cut); bindErr != nil {
			return errors.Join(err, bindErr)
		}
	}
	return err
}

func (p *Pool) queryAtCut(ctx context.Context, cut asof.Cut, sql string, args []any) (pgx.Rows, error) {
	bound, err := asof.Bind(sql, cut)
	if err != nil {
		return nil, failedAtCut(sql, err)
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return nil, failedAtCut(sql, err)
	}
	obs := startObservation(ctx, tx, RanStatement{SQL: sql})
	rows, err := tx.Query(ctx, bound, boundArgs(sql, bound, args)...)
	if err != nil {
		endRead(ctx, tx)
		return nil, obs.finish(pgconn.CommandTag{}, err)
	}
	release := hold(ctx)
	return protectRows(rows, nil, func() {
		endRead(ctx, tx)
		if release != nil {
			release()
		}
	}, obs), nil
}

func (p *Pool) queryRowAtCut(ctx context.Context, cut asof.Cut, sql string, args []any) pgx.Row {
	bound, err := asof.Bind(sql, cut)
	if err != nil {
		return errRow{err: failedAtCut(sql, err)}
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return errRow{err: failedAtCut(sql, err)}
	}
	if observingCensus() {
		obs := startObservation(ctx, tx, RanStatement{SQL: sql})
		rows, err := tx.Query(ctx, bound, boundArgs(sql, bound, args)...)
		if err != nil {
			endRead(ctx, tx)
			return errRow{err: obs.finish(pgconn.CommandTag{}, err)}
		}
		return batchRow{rows: protectRows(rows, nil, func() { endRead(ctx, tx) }, obs)}
	}
	return cutRow{ctx: ctx, row: tx.QueryRow(ctx, bound, boundArgs(sql, bound, args)...), tx: tx}
}

func (p *Pool) execAtCut(ctx context.Context, cut asof.Cut, sql string, args []any) (pgconn.CommandTag, error) {
	bound, err := asof.Bind(sql, cut)
	if err != nil {
		return pgconn.CommandTag{}, failedAtCut(sql, err)
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return pgconn.CommandTag{}, failedAtCut(sql, err)
	}
	defer endRead(ctx, tx)
	obs := startObservation(ctx, tx, RanStatement{SQL: sql})
	tag, err := tx.Exec(ctx, bound, boundArgs(sql, bound, args)...)
	return tag, obs.finish(tag, err)
}

// failedAtCut tells the census it observed nothing of sql, a statement under a cut that its bind or
// its transaction's begin refused before it ran, and answers err.
func failedAtCut(sql string, err error) error {
	recordUnobserved(classCensus, RanStatement{SQL: sql}, txrecord.UnobservedFailed)
	return err
}

func (p *Pool) sendBatchAtCut(ctx context.Context, cut asof.Cut, batch *pgx.Batch) pgx.BatchResults {
	if batch.Len() == 0 {
		return p.pool.SendBatch(ctx, batch)
	}
	statements, err := bindBatch(batch, cut)
	if err != nil {
		unobservedBatch(classCensus, batch, txrecord.UnobservedFailed)
		return errBatchResults{err: err}
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		unobservedBatch(classCensus, batch, txrecord.UnobservedFailed)
		return errBatchResults{err: err}
	}
	return &cutBatchResults{ctx: ctx, tx: tx, statements: statements, ownTx: true}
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

type cutStatement struct {
	sql      string
	args     []any
	fn       func(pgx.BatchResults) error
	original RanStatement
}

func bindBatch(batch *pgx.Batch, cut asof.Cut) ([]cutStatement, error) {
	statements := make([]cutStatement, len(batch.QueuedQueries))
	for index, queued := range batch.QueuedQueries {
		bound, err := asof.Bind(queued.SQL, cut)
		if err != nil {
			return nil, err
		}
		statements[index] = cutStatement{sql: bound, args: boundArgs(queued.SQL, bound, queued.Arguments), fn: queued.Fn,
			original: RanStatement{SQL: queued.SQL}}
	}
	return statements, nil
}

type cutBatchResults struct {
	ctx        context.Context
	tx         pgx.Tx
	statements []cutStatement
	ownTx      bool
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
	observation := startObservation(b.ctx, b.tx, statement.original)
	tag, err := b.tx.Exec(b.ctx, statement.sql, statement.args...)
	observation.finish(tag, err)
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
	observation := startObservation(b.ctx, b.tx, statement.original)
	rows, err := b.tx.Query(b.ctx, statement.sql, statement.args...)
	if err != nil {
		b.err = observation.finish(pgconn.CommandTag{}, err)
		return failedRows(b.err), b.err
	}
	b.rows = protectRows(rows, nil, nil, observation)
	return b.rows, nil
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
	if b.err != nil {
		for _, statement := range b.statements[b.next:] {
			recordUnobserved(classCensus, statement.original, txrecord.UnobservedFailed)
		}
	}
	b.closed = true
	if b.ownTx {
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
