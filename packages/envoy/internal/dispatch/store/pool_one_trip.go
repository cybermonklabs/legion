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

// SendBatchInOneTrip sends the batch in one exchange without preparing named statements. Parameters
// use their Go types' text encodings, as in pgx.QueryExecModeExec, and a statement whose arguments
// lead with an option of pgx's is refused. Close the results to finish the batch and release its
// connection.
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

// SendTxBatchInOneTrip sends the batch on a transaction opened on this pool without ending it. The
// decorator that wrapped the transaction unwraps it. A transaction that is still another's wrapper
// is refused: the connection under it would send what the wrapper never saw.
func (p *Pool) SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	if err := refuseOneTripOptions(batch); err != nil {
		return errBatchResults{err: err}
	}
	return p.conn.SendTxBatchInOneTrip(ctx, tx, batch)
}

func (c baseConn) SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	if tracked, ok := tx.(*trackedTx); ok {
		tx = tracked.Tx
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
	return startOneTrip(ctx, batch, c.p.batchTracer, tx.Conn(), nil)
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
	arguments := make([]pgx.ExtendedQueryBuilder, batch.Len())
	for i, queued := range batch.QueuedQueries {
		if err := arguments[i].Build(conn.TypeMap(), nil, queued.Arguments); err != nil {
			results.err = fmt.Errorf("store: encode arguments to statement %q: %w", queued.SQL, err)
			_ = results.Close()
			return results
		}
	}
	results.pipeline = conn.PgConn().StartPipeline(results.ctx)
	if ctx.Value(newTextsKey{}) != nil {
		for i, queued := range batch.QueuedQueries {
			results.pipeline.SendQueryParams(queued.SQL, arguments[i].ParamValues, nil, arguments[i].ParamFormats, nil)
		}
	} else {
		results.names = namesOf(conn.PgConn())
		results.parsed = results.names.send(results.pipeline, batch, arguments)
		results.closes = len(results.names.drop)
	}
	results.err = results.pipeline.Sync()
	return results
}

type newTextsKey struct{}

// WithNewTexts is ctx under which a one-trip batch names no statement on its connection: the
// batch's texts are of this one request.
func WithNewTexts(ctx context.Context) context.Context {
	return context.WithValue(ctx, newTextsKey{}, true)
}

const statementNamesKey = "dispatch.store.statementNames"

const keptStatementNames = 256

// statementNames are the statements that one-trip batches named on one connection. A name is used
// once, so a Parse that was never answered cannot make a later one fail.
type statementNames struct {
	last, batches int
	held          map[string]*statementName
	drop          []string
}

type statementName struct {
	name string
	used int
}

func namesOf(conn *pgconn.PgConn) *statementNames {
	custom := conn.CustomData()
	names, ok := custom[statementNamesKey].(*statementNames)
	if !ok {
		names = &statementNames{held: map[string]*statementName{}}
		custom[statementNamesKey] = names
	}
	return names
}

func (n *statementNames) send(pipeline *pgconn.Pipeline, batch *pgx.Batch, arguments []pgx.ExtendedQueryBuilder) []string {
	n.batches++
	for _, name := range n.drop {
		pipeline.SendDeallocate(name)
	}
	parsed := make([]string, batch.Len())
	fresh := map[string]string{}
	for i, queued := range batch.QueuedQueries {
		var name string
		if held, ok := n.held[queued.SQL]; ok {
			held.used = n.batches
			name = held.name
		} else if name = fresh[queued.SQL]; name == "" {
			n.last++
			name = fmt.Sprintf("one_trip_%d", n.last)
			fresh[queued.SQL], parsed[i] = name, name
			pipeline.SendPrepare(name, queued.SQL, nil)
		}
		pipeline.SendQueryPrepared(name, arguments[i].ParamValues, arguments[i].ParamFormats, nil)
	}
	return parsed
}

func (n *statementNames) forget(sql string) {
	if held, ok := n.held[sql]; ok {
		delete(n.held, sql)
		n.drop = append(n.drop, held.name)
	}
}

func (n *statementNames) settle(queued []*pgx.QueuedQuery, parsed []string, err error) {
	var refused *pgconn.PgError
	failed := errors.As(err, &refused)
	for i, statement := range queued {
		if held := n.held[statement.SQL]; parsed[i] != "" && (held == nil || held.name != parsed[i]) {
			n.drop = append(n.drop, parsed[i])
		}
		if failed {
			n.forget(statement.SQL)
		}
	}
	for len(n.held) > keptStatementNames {
		oldest := ""
		for sql, held := range n.held {
			if oldest == "" || held.used < n.held[oldest].used {
				oldest = sql
			}
		}
		n.forget(oldest)
	}
}

type oneTripResults struct {
	ctx     context.Context
	conn    *pgx.Conn
	release func()
	tracer  pgx.BatchTracer
	queued  []*pgx.QueuedQuery
	next    int
	rows    *oneTripRows
	err     error
	closed  bool

	pipeline *pgconn.Pipeline
	names    *statementNames
	parsed   []string
	closes   int
}

func (r *oneTripResults) answer(index int) (*pgconn.ResultReader, error) {
	for ; r.closes > 0; r.closes-- {
		if _, err := r.pipeline.GetResults(); err != nil {
			return nil, err
		}
		r.names.drop = r.names.drop[1:]
	}
	if r.names != nil && r.parsed[index] != "" {
		if _, err := r.pipeline.GetResults(); err != nil {
			return nil, err
		}
		r.names.held[r.queued[index].SQL] = &statementName{name: r.parsed[index], used: r.names.batches}
	}
	answer, err := r.pipeline.GetResults()
	if err != nil {
		return nil, err
	}
	reader, ok := answer.(*pgconn.ResultReader)
	if !ok {
		return nil, fmt.Errorf("store: a one-trip batch was answered %T for a statement's result", answer)
	}
	return reader, nil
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
	reader, err := r.answer(r.next - 1)
	if err != nil {
		r.err = err
		r.trace(queued, started, pgconn.CommandTag{}, r.err)
		return nil, nil, r.err
	}
	return queued, reader, nil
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
	return batchRow{rows: rows}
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
	if r.pipeline != nil {
		if err := r.pipeline.Close(); r.err == nil {
			r.err = err
		}
	}
	if r.names != nil {
		r.names.settle(r.queued, r.parsed, r.err)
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
