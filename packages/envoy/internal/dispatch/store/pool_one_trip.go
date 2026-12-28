package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

// SendBatchInOneTrip sends the batch in one exchange without preparing named statements, unless a
// decorator the pool was opened with sends it another way. Parameters use their Go types' text
// encodings, as in pgx.QueryExecModeExec, and a statement whose arguments lead with an option of
// pgx's is refused. Close the results to finish the batch and release its connection.
func (p *Pool) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := p.guard(ctx); err != nil {
		return errBatchResults{err: err}
	}
	if err := refuseOneTripOptions(batch); err != nil {
		return errBatchResults{err: err}
	}
	return p.conn.SendBatchInOneTrip(ctx, batch)
}

func (c baseConn) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if batch.Len() == 0 {
		return &oneTripResults{}
	}
	pooled, err := c.p.pgxFor(ctx).Acquire(ctx)
	if err != nil {
		return errBatchResults{err: err}
	}
	release := poolguard.Hold(ctx)
	return startOneTrip(ctx, batch, c.p.batchTracer, pooled.Conn(), func() {
		pooled.Release()
		release()
	})
}

// SendTxBatchInOneTrip sends the batch on a transaction opened on this pool without ending it. A
// transaction that a decorator wrapped sends the batch itself, whatever the call's context carries,
// and one that cannot is refused: the connection under it would send what the decorator never saw.
func (p *Pool) SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	if err := refuseOneTripOptions(batch); err != nil {
		return errBatchResults{err: err}
	}
	switch t := tx.(type) {
	case interface {
		SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
	}:
		return t.SendBatchInOneTrip(ctx, batch)
	case *trackedTx:
		tx = t.Tx
	}
	if _, plain := tx.(*pgxpool.Tx); !plain {
		return errBatchResults{err: fmt.Errorf("store: a %T sends no one-trip batch", tx)}
	}
	if err := tx.SendBatch(ctx, &pgx.Batch{}).Close(); err != nil {
		return errBatchResults{err: err}
	}
	if batch.Len() == 0 {
		return &oneTripResults{}
	}
	return startOneTrip(ctx, batch, p.batchTracer, tx.Conn(), func() {})
}

func refuseOneTripOptions(batch *pgx.Batch) error {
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

func startOneTrip(ctx context.Context, batch *pgx.Batch, tracer pgx.BatchTracer, conn *pgx.Conn, release func()) pgx.BatchResults {
	results := &oneTripResults{ctx: ctx, conn: conn, release: release, tracer: tracer, queued: batch.QueuedQueries}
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

type oneTripResults struct {
	ctx     context.Context
	conn    *pgx.Conn
	release func()
	tracer  pgx.BatchTracer
	multi   *pgconn.MultiResultReader
	queued  []*pgx.QueuedQuery
	next    int
	rows    *oneTripRows
	err     error
	closed  bool
}

func (r *oneTripResults) result(started time.Time) (*pgx.QueuedQuery, *pgconn.ResultReader, error) {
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

func (r *oneTripResults) Exec() (pgconn.CommandTag, error) {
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

func (r *oneTripResults) Query() (pgx.Rows, error) {
	started := time.Now()
	queued, reader, err := r.result(started)
	if err != nil {
		rows, _ := pgx.FailedBatchResults(&pgx.Batch{}, err).Query()
		return rows, err
	}
	r.rows = &oneTripRows{Rows: pgx.RowsFromResultReader(r.conn.TypeMap(), reader), results: r, queued: queued, started: started}
	return r.rows, nil
}

func (r *oneTripResults) QueryRow() pgx.Row {
	rows, _ := r.Query()
	return oneTripRow{rows: rows}
}

func (r *oneTripResults) Close() error {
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
	if r.release != nil {
		r.release()
	}
	return r.err
}

func (r *oneTripResults) closeRows() {
	if r.rows == nil {
		return
	}
	r.rows.Close()
	if r.err == nil {
		r.err = r.rows.Err()
	}
	r.rows = nil
}

func (r *oneTripResults) Tx() pgx.Tx { return nil }

func (r *oneTripResults) trace(queued *pgx.QueuedQuery, started time.Time, tag pgconn.CommandTag, err error) {
	if r.tracer != nil {
		r.tracer.TraceBatchQuery(r.ctx, r.conn, pgx.TraceBatchQueryData{
			SQL: queued.SQL, Args: queued.Arguments, CommandTag: tag, Err: err, ReadStartTime: started,
		})
	}
}

type oneTripRows struct {
	pgx.Rows
	results *oneTripResults
	queued  *pgx.QueuedQuery
	started time.Time
	closed  bool
}

func (r *oneTripRows) Conn() *pgx.Conn { return r.results.conn }

func (r *oneTripRows) Close() {
	if r.closed {
		return
	}
	r.closed = true
	r.Rows.Close()
	r.results.trace(r.queued, r.started, r.CommandTag(), r.Err())
}

func (r *oneTripRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *oneTripRows) Scan(dest ...any) error {
	if err := r.Rows.Scan(dest...); err != nil {
		r.Close()
		return err
	}
	return nil
}

func (r *oneTripRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.Close()
	}
	return values, err
}

type oneTripRow struct{ rows pgx.Rows }

func (r oneTripRow) Scan(dest ...any) error {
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
