package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/poolguard"
)

// SendBatchInOneTrip sends the batch in one exchange without preparing named statements. At a
// cut it binds every statement and sends each in its own exchange, in one read-only transaction.
// Parameters use their Go types' text encodings, as in pgx.QueryExecModeExec. Close the results
// to finish the batch and release its connection.
func (p *Pool) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := p.guard(ctx); err != nil {
		return errBatchResults{err: err}
	}
	if batch.Len() == 0 {
		return &cutBatchResults{}
	}
	statements, rewrites, err := oneTripStatements(batch)
	if err != nil {
		return errBatchResults{err: err}
	}
	cut, atCut := asof.CutFrom(ctx)
	source := p.pgxFor(ctx)
	var bindAt *asof.Cut
	if atCut {
		source, bindAt = p.pool, &cut
	}
	pooled, err := source.Acquire(ctx)
	if err != nil {
		return errBatchResults{err: err}
	}
	release := poolguard.Hold(ctx)
	conn := pooled.Conn()
	if err := prepareOneTrip(ctx, conn, statements, rewrites, bindAt); err != nil {
		pooled.Release()
		release()
		return errBatchResults{err: err}
	}
	var ownTx pgx.Tx
	if atCut {
		ownTx, err = conn.BeginTx(ctx, readAtCut)
		if err != nil {
			pooled.Release()
			release()
			return errBatchResults{err: err}
		}
	}
	return startOneTrip(ctx, batch, statements, p.batchTracer, oneTripTarget{
		conn: conn, pooled: pooled, ownTx: ownTx, atCut: atCut, release: release,
	})
}

// SendTxBatchInOneTrip sends the batch on a transaction opened on this pool without ending it.
// The transaction's cut, if any, determines how to bind and send the batch, not the call's context.
func (p *Pool) SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	var cut *asof.Cut
unwrap:
	for {
		switch t := tx.(type) {
		case *cutTx:
			cut, tx = &t.cut, t.Tx
		case *trackedTx:
			tx = t.Tx
		default:
			break unwrap
		}
	}
	// Tx.Conn does not check whether the transaction (or savepoint) has ended. pgx checks
	// that in Tx.SendBatch even with an empty batch, which sends nothing on the wire.
	if err := tx.SendBatch(ctx, &pgx.Batch{}).Close(); err != nil {
		return errBatchResults{err: err}
	}
	if batch.Len() == 0 {
		return &cutBatchResults{}
	}
	statements, rewrites, err := oneTripStatements(batch)
	if err != nil {
		return errBatchResults{err: err}
	}
	conn := tx.Conn()
	if err := prepareOneTrip(ctx, conn, statements, rewrites, cut); err != nil {
		return errBatchResults{err: err}
	}
	return startOneTrip(ctx, batch, statements, p.batchTracer, oneTripTarget{conn: conn, atCut: cut != nil})
}

type oneTripRewrite struct {
	index int
	by    pgx.QueryRewriter
}

// Check all options before acquiring a connection or opening a transaction. Neither needs to
// run if a later statement asks for a result format we cannot send.
func oneTripStatements(batch *pgx.Batch) ([]cutStatement, []oneTripRewrite, error) {
	statements := make([]cutStatement, batch.Len())
	var rewrites []oneTripRewrite
	for i, queued := range batch.QueuedQueries {
		args, rewriter, err := oneTripOptions(queued.SQL, queued.Arguments)
		if err != nil {
			return nil, nil, err
		}
		statements[i] = cutStatement{sql: queued.SQL, args: args, fn: queued.Fn}
		if rewriter != nil {
			rewrites = append(rewrites, oneTripRewrite{index: i, by: rewriter})
		}
	}
	return statements, rewrites, nil
}

func oneTripOptions(sql string, args []any) ([]any, pgx.QueryRewriter, error) {
	var rewriter pgx.QueryRewriter
	for len(args) > 0 {
		switch opt := args[0].(type) {
		case pgx.QueryRewriter:
			rewriter = opt
		case pgx.QueryExecMode:
		case pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			return nil, nil, fmt.Errorf("store: statement %q cannot use %T in a one-trip batch", sql, opt)
		default:
			return args, rewriter, nil
		}
		args = args[1:]
	}
	return args, rewriter, nil
}

func prepareOneTrip(ctx context.Context, conn *pgx.Conn, statements []cutStatement, rewrites []oneTripRewrite, cut *asof.Cut) error {
	for _, rewrite := range rewrites {
		statement := &statements[rewrite.index]
		sql, args, err := rewrite.by.RewriteQuery(ctx, conn, statement.sql, statement.args)
		if err != nil {
			return fmt.Errorf("store: rewrite statement %q: %w", statement.sql, err)
		}
		args, _, err = oneTripOptions(sql, args)
		if err != nil {
			return err
		}
		statement.sql, statement.args = sql, args
	}
	if cut != nil {
		for i := range statements {
			bound, err := asof.Bind(statements[i].sql, *cut)
			if err != nil {
				return err
			}
			statements[i].sql = bound
		}
	}
	return nil
}

// oneTripWire reads results from a pipeline already sent at the present, or sends the next
// statement when the caller asks for its result at a cut.
type oneTripWire struct {
	ctx     context.Context
	conn    *pgx.Conn
	pooled  *pgxpool.Conn
	release func()
	tracer  pgx.BatchTracer
	multi   *pgconn.MultiResultReader
}

type oneTripTarget struct {
	conn    *pgx.Conn
	pooled  *pgxpool.Conn
	ownTx   pgx.Tx
	atCut   bool
	release func()
}

func startOneTrip(ctx context.Context, batch *pgx.Batch, statements []cutStatement, tracer pgx.BatchTracer, target oneTripTarget) pgx.BatchResults {
	conn := target.conn
	wire := &oneTripWire{ctx: ctx, conn: conn, pooled: target.pooled, release: target.release, tracer: tracer}
	results := &cutBatchResults{ctx: ctx, tx: target.ownTx, own: target.ownTx != nil, statements: statements, wire: wire}
	if tracer != nil {
		// The batch timer needs each statement, but the argument releaser must not mark
		// this connection: only this call's builder holds the encoded arguments.
		queries := make([]pgx.QueuedQuery, batch.Len())
		traced := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, batch.Len())}
		for i, queued := range batch.QueuedQueries {
			queries[i].SQL = queued.SQL
			traced.QueuedQueries[i] = &queries[i]
		}
		wire.ctx = tracer.TraceBatchStart(ctx, conn, pgx.TraceBatchStartData{Batch: traced})
	}
	if !target.atCut {
		var encoded pgconn.Batch
		var builder pgx.ExtendedQueryBuilder
		for _, statement := range statements {
			if err := encodeOneTrip(conn, &builder, statement); err != nil {
				results.err = err
				_ = results.Close()
				return results
			}
			encoded.ExecParams(statement.sql, builder.ParamValues, nil, builder.ParamFormats, nil)
		}
		wire.multi = conn.PgConn().ExecBatch(wire.ctx, &encoded)
	}
	return results
}

func encodeOneTrip(conn *pgx.Conn, builder *pgx.ExtendedQueryBuilder, statement cutStatement) error {
	if err := builder.Build(conn.TypeMap(), nil, statement.args); err != nil {
		return fmt.Errorf("store: encode arguments to statement %q: %w", statement.sql, err)
	}
	return nil
}

func (w *oneTripWire) result(statement cutStatement) (*pgconn.ResultReader, error) {
	if w.multi != nil {
		if w.multi.NextResult() {
			return w.multi.ResultReader(), nil
		}
		if err := w.multi.Close(); err != nil {
			return nil, err
		}
		return nil, errors.New("no more results in batch")
	}
	var builder pgx.ExtendedQueryBuilder
	if err := encodeOneTrip(w.conn, &builder, statement); err != nil {
		return nil, err
	}
	return w.conn.PgConn().ExecParams(w.ctx, statement.sql, builder.ParamValues, nil, builder.ParamFormats, nil), nil
}

func (w *oneTripWire) exec(statement cutStatement) (pgconn.CommandTag, error) {
	started := time.Now()
	reader, err := w.result(statement)
	var tag pgconn.CommandTag
	if err == nil {
		tag, err = reader.Close()
	}
	w.traceQuery(statement, started, tag, err)
	return tag, err
}

func (w *oneTripWire) query(statement cutStatement) (pgx.Rows, error) {
	started := time.Now()
	reader, err := w.result(statement)
	if err != nil {
		w.traceQuery(statement, started, pgconn.CommandTag{}, err)
		return nil, err
	}
	return &oneTripRows{Rows: pgx.RowsFromResultReader(w.conn.TypeMap(), reader), wire: w, statement: statement, started: started}, nil
}

func (w *oneTripWire) traceQuery(statement cutStatement, started time.Time, tag pgconn.CommandTag, err error) {
	if w.tracer != nil {
		w.tracer.TraceBatchQuery(w.ctx, w.conn, pgx.TraceBatchQueryData{
			SQL: statement.sql, Args: statement.args, CommandTag: tag, Err: err, ReadStartTime: started,
		})
	}
}

func (w *oneTripWire) close(err error) error {
	if w.multi != nil {
		if drainErr := w.multi.Close(); err == nil {
			err = drainErr
		}
	}
	if w.tracer != nil {
		w.tracer.TraceBatchEnd(w.ctx, w.conn, pgx.TraceBatchEndData{Err: err})
	}
	return err
}

// pgx's row adapter decodes the result but does not trace it; as with pgx rows, report the tag
// and the error (including a scan error) when the rows close.
type oneTripRows struct {
	pgx.Rows
	wire      *oneTripWire
	statement cutStatement
	started   time.Time
	closed    bool
}

func (r *oneTripRows) Conn() *pgx.Conn { return r.wire.conn }

func (r *oneTripRows) Close() {
	if r.closed {
		return
	}
	r.closed = true
	r.Rows.Close()
	r.wire.traceQuery(r.statement, r.started, r.CommandTag(), r.Err())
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
