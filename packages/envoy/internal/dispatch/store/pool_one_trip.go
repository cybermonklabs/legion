package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// SendBatchInOneTrip sends the batch in one exchange once its connection has prepared the batch's
// texts, and in one exchange under a cut too. A batch that begins a transaction (pgx.Batch.BeginTx) is
// refused, and so is a statement whose arguments lead with an option of pgx's. Close the results to
// finish the batch and release its connection. An error that a callback makes itself, such as a missing
// row, ends the callbacks and is Close's answer; pgx never sees it, because pgx drops each prepared
// statement of a batch whose callback fails.
func (p *Pool) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := p.guard(ctx); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if err := refuseOneTripOptions(batch); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if err := refuseBareBatch(batch); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	return p.conn.SendBatchInOneTrip(ctx, AttemptFrom(ctx).bareBatch(batch))
}

func (c baseConn) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	results, prepared := keepOwnErrors(batch)
	results.BatchResults = c.SendBatch(ctx, prepared)
	return results
}

// SendTxBatchInOneTrip sends the batch as SendBatchInOneTrip does, on a transaction opened on this
// pool, without ending it. The decorator that wrapped the transaction unwraps it. A transaction that
// is still another's wrapper is refused: the connection under it would send what the wrapper never
// saw.
func (p *Pool) SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	if err := refuseOneTripOptions(batch); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if turn, ok := tx.(*turnTx); ok {
		tx = turn.Tx
	}
	return p.conn.SendTxBatchInOneTrip(ctx, tx, batch)
}

func (c baseConn) SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	if _, ok := tx.(*classedTx); !ok {
		return pgx.FailedBatchResults(batch, fmt.Errorf("store: a %T sends no one-trip batch", tx))
	}
	results, prepared := keepOwnErrors(batch)
	results.BatchResults = tx.SendBatch(ctx, prepared)
	return results
}

// SendTxBatchUnnamed sends a batch in one exchange that prepares nothing, for texts a decorator bound
// to a cut: none stays on its connection as a prepared statement. Only a transaction that began
// read-only sends one.
func (c baseConn) SendTxBatchUnnamed(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	opened, ok := tx.(*classedTx)
	if !ok {
		return pgx.FailedBatchResults(batch, fmt.Errorf("store: a %T sends no one-trip batch", tx))
	}
	recorded, sent, err := opened.recordBatch(ctx, batch, true)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	defer sent()
	if err := opened.switchRole(ctx); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if err := opened.inner.SendBatch(ctx, &pgx.Batch{}).Close(); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if recorded.Len() == 0 {
		return &unnamedResults{}
	}
	opened.state.role.passSection(recorded)
	return opened.state.attempt.results(opened.followRole(recorded, sendUnnamed(ctx, recorded, c.p.batchTracer, opened.inner.Conn())))
}

type preparedResults struct {
	pgx.BatchResults
	own error
}

func keepOwnErrors(batch *pgx.Batch) (*preparedResults, *pgx.Batch) {
	results := new(preparedResults)
	prepared := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, batch.Len())}
	for i, queued := range batch.QueuedQueries {
		prepared.QueuedQueries[i] = &pgx.QueuedQuery{SQL: queued.SQL, Arguments: queued.Arguments, Fn: results.keepOwnError(queued.Fn)}
	}
	return results, prepared
}

func (r *preparedResults) keepOwnError(callback func(pgx.BatchResults) error) func(pgx.BatchResults) error {
	if callback == nil {
		return nil
	}
	return func(results pgx.BatchResults) error {
		if r.own != nil {
			_, err := results.Exec()
			return err
		}
		err := callback(results)
		var refused *pgconn.PgError
		if errors.As(err, &refused) {
			return err
		}
		r.own = err
		return nil
	}
}

func (r *preparedResults) Close() error {
	err := r.BatchResults.Close()
	if r.own != nil {
		return r.own
	}
	return err
}

func refuseOneTripOptions(batch *pgx.Batch) error {
	if err := refuseBatchBegin(batch); err != nil {
		return err
	}
	for _, queued := range batch.QueuedQueries {
		if len(queued.Arguments) == 0 {
			continue
		}
		switch option := queued.Arguments[0].(type) {
		case pgx.QueryExecMode, pgx.QueryRewriter, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			return fmt.Errorf("store: statement %q cannot use %T in a one-trip batch", queued.SQL, option)
		}
	}
	return nil
}

func sendUnnamed(ctx context.Context, batch *pgx.Batch, tracer pgx.BatchTracer, conn *pgx.Conn) pgx.BatchResults {
	results := &unnamedResults{ctx: ctx, conn: conn, tracer: tracer, queued: batch.QueuedQueries}
	if tracer != nil {
		queries := make([]pgx.QueuedQuery, batch.Len())
		traced := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, batch.Len())}
		for i, queued := range batch.QueuedQueries {
			queries[i].SQL = queued.SQL
			traced.QueuedQueries[i] = &queries[i]
		}
		results.ctx = tracer.TraceBatchStart(ctx, conn, pgx.TraceBatchStartData{Batch: traced})
	}
	var encoded pgconn.Batch
	var builder pgx.ExtendedQueryBuilder
	for _, queued := range batch.QueuedQueries {
		if err := builder.Build(conn.TypeMap(), nil, queued.Arguments); err != nil {
			results.err = fmt.Errorf("store: encode arguments to statement %q: %w", queued.SQL, err)
			_ = results.Close()
			return results
		}
		encoded.ExecParams(queued.SQL, builder.ParamValues, nil, builder.ParamFormats, nil)
	}
	results.multi = conn.PgConn().ExecBatch(results.ctx, &encoded)
	return results
}

type unnamedResults struct {
	ctx    context.Context
	conn   *pgx.Conn
	tracer pgx.BatchTracer
	multi  *pgconn.MultiResultReader
	queued []*pgx.QueuedQuery
	next   int
	rows   *tracedRows
	err    error
	closed bool
}

func (r *unnamedResults) result(started time.Time) (*pgx.QueuedQuery, *pgconn.ResultReader, error) {
	if r.err != nil {
		return nil, nil, r.err
	}
	if r.closed {
		return nil, nil, errors.New("batch already closed")
	}
	r.closeRows()
	if r.err != nil {
		return nil, nil, r.err
	}
	if r.next == len(r.queued) {
		return nil, nil, errors.New("no more results in batch")
	}
	queued := r.queued[r.next]
	r.next++
	if r.multi.NextResult() {
		return queued, r.multi.ResultReader(), nil
	}
	r.err = r.multi.Close()
	if r.err == nil {
		r.err = errors.New("no more results in batch")
	}
	r.trace(queued, started, pgconn.CommandTag{}, r.err)
	return nil, nil, r.err
}

func (r *unnamedResults) Exec() (pgconn.CommandTag, error) {
	started := time.Now()
	queued, reader, err := r.result(started)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := reader.Close()
	r.trace(queued, started, tag, err)
	r.err = err
	return tag, err
}

func (r *unnamedResults) Query() (pgx.Rows, error) {
	started := time.Now()
	queued, reader, err := r.result(started)
	if err != nil {
		rows, _ := pgx.FailedBatchResults(&pgx.Batch{}, err).Query()
		return rows, err
	}
	r.rows = &tracedRows{Rows: pgx.RowsFromResultReader(r.conn.TypeMap(), reader), conn: r.conn, end: func(tag pgconn.CommandTag, err error) {
		r.trace(queued, started, tag, err)
	}}
	return r.rows, nil
}

func (r *unnamedResults) QueryRow() pgx.Row {
	rows, _ := r.Query()
	return batchRow{rows: rows}
}

func (r *unnamedResults) Close() error {
	if r.closed {
		return r.err
	}
	r.closeRows()
	for r.err == nil && r.next < len(r.queued) {
		if fn := r.queued[r.next].Fn; fn != nil {
			if err := fn(r); err != nil {
				r.err = err
			}
		} else {
			_, _ = r.Exec()
		}
		r.closeRows()
	}
	r.closed = true
	if r.multi != nil {
		if err := r.multi.Close(); r.err == nil {
			r.err = err
		}
	}
	if r.tracer != nil {
		r.tracer.TraceBatchEnd(r.ctx, r.conn, pgx.TraceBatchEndData{Err: r.err})
	}
	return r.err
}

func (r *unnamedResults) closeRows() {
	if r.rows == nil {
		return
	}
	r.rows.Close()
	if r.err == nil {
		r.err = r.rows.Err()
	}
	r.rows = nil
}

func (r *unnamedResults) Tx() pgx.Tx { return nil }

func (r *unnamedResults) trace(queued *pgx.QueuedQuery, started time.Time, tag pgconn.CommandTag, err error) {
	if r.tracer != nil {
		r.tracer.TraceBatchQuery(r.ctx, r.conn, pgx.TraceBatchQueryData{
			SQL: queued.SQL, Args: queued.Arguments, CommandTag: tag, Err: err, ReadStartTime: started,
		})
	}
}

type tracedRows struct {
	pgx.Rows
	conn   *pgx.Conn
	end    func(tag pgconn.CommandTag, err error)
	closed bool
}

func (r *tracedRows) Conn() *pgx.Conn { return r.conn }

func (r *tracedRows) Close() {
	if r.closed {
		return
	}
	r.closed = true
	r.Rows.Close()
	r.end(r.CommandTag(), r.Err())
}

func (r *tracedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *tracedRows) Scan(dest ...any) error {
	if err := r.Rows.Scan(dest...); err != nil {
		r.Close()
		return err
	}
	return nil
}

func (r *tracedRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.Close()
	}
	return values, err
}
