package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

type baseConn struct{ p *Pool }

func (c baseConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	target, viewer, err := c.p.routeStatement(ctx, sql)
	if err != nil {
		return failedRows(err), err
	}
	if viewer != nil {
		return target.queryViewed(ctx, viewer, sql, args)
	}
	return queryOn(ctx, target.pgxFor(ctx), sql, args...)
}

func queryOn(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) (pgx.Rows, error) {
	conn, err := checkedConn(ctx, pool)
	if err != nil {
		return failedRows(err), err
	}
	if err := refuseWrittenArguments(conn.Conn(), args); err != nil {
		conn.Release()
		return failedRows(err), err
	}
	attempt := AttemptFrom(ctx)
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		conn.Release()
		attempt.refused(err, AtStatement)
		return failedRows(err), err
	}
	return &trackedRows{Rows: attempt.rows(rows), release: conn.Release}, nil
}

func (c baseConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	target, viewer, err := c.p.routeStatement(ctx, sql)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	if viewer != nil {
		return target.queryRowViewed(ctx, viewer, sql, args)
	}
	return queryRowOn(ctx, target.pgxFor(ctx), sql, args...)
}

func queryRowOn(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) pgx.Row {
	conn, err := checkedConn(ctx, pool)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	if err := refuseWrittenArguments(conn.Conn(), args); err != nil {
		conn.Release()
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return heldRow{row: AttemptFrom(ctx).row(conn.QueryRow(ctx, sql, args...)), release: conn.Release}
}

func (c baseConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	target, viewer, err := c.p.routeStatement(ctx, sql)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if viewer != nil {
		return target.execViewed(ctx, viewer, sql, args)
	}
	conn, err := checkedConn(ctx, target.pgxFor(ctx))
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer conn.Release()
	if err := refuseWrittenArguments(conn.Conn(), args); err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := conn.Exec(ctx, sql, args...)
	AttemptFrom(ctx).refused(err, AtStatement)
	return tag, err
}

func (c baseConn) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	target, viewer, err := c.p.route(ctx)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if viewer != nil {
		return target.sendBatchViewed(ctx, viewer, batch)
	}
	conn, err := checkedConn(ctx, target.pgxFor(ctx))
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if err := refuseBatchMode(conn.Conn(), batch); err != nil {
		conn.Release()
		return pgx.FailedBatchResults(batch, err)
	}
	attempt := AttemptFrom(ctx)
	return heldResults{BatchResults: attempt.results(conn.SendBatch(ctx, attempt.batch(batch))), release: conn.Release}
}

type heldRow struct {
	row     pgx.Row
	release func()
}

func (r heldRow) Scan(dest ...any) error {
	defer r.release()
	return r.row.Scan(dest...)
}

type heldResults struct {
	pgx.BatchResults
	release func()
}

func (r heldResults) Close() error {
	defer r.release()
	return r.BatchResults.Close()
}

func (p *Pool) guard(ctx context.Context) error {
	if err := poolguard.Check(ctx); err != nil {
		logRefusal()
		return err
	}
	return nil
}

// Query runs a query on a pooled connection. The rows hold that connection until they close,
// so the caller counts as holding one for as long as they are open. A cursor is one of this
// pool's three connection-holders - a transaction, an open cursor, and a connection taken
// with Acquire (a document room writer's, which holdRoom marks with HoldsConnection) - and work
// done inside the loop - a publish, a follower lookup, a write per row - is exactly the shape
// that wedges the pool.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.query(ctx, sql, args)
}

func (p *Pool) query(ctx context.Context, sql string, args []any) (pgx.Rows, error) {
	if _, err := admittedClass(sql, args); err != nil {
		return nil, err
	}
	sql, args = AttemptFrom(ctx).bareStatement(sql, args)
	rows, err := p.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if !poolguard.Tracked(ctx) {
		return rows, nil
	}
	release := poolguard.Hold(ctx)
	return &trackedRows{Rows: rows, release: release}, nil
}

// trackedRows clears the caller's mark when pgx hands the cursor's connection back: an
// explicit Close, a Next that runs out of rows, or a Scan or Values error, which pgx treats as
// fatal and closes the rows on.
type trackedRows struct {
	pgx.Rows
	release func()
}

func (r *trackedRows) Close() {
	defer r.release()
	r.Rows.Close()
}

func (r *trackedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.release()
	return false
}

func (r *trackedRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.release()
	}
	return err
}

func (r *trackedRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.release()
	}
	return values, err
}

// QueryRow runs a single-row query on a pooled connection.
func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := p.guard(ctx); err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return p.queryRow(ctx, sql, args)
}

func (p *Pool) queryRow(ctx context.Context, sql string, args []any) pgx.Row {
	if _, err := admittedClass(sql, args); err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	sql, args = AttemptFrom(ctx).bareStatement(sql, args)
	return p.conn.QueryRow(ctx, sql, args...)
}

// Exec runs a statement on a pooled connection.
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := p.guard(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	if _, err := admittedClass(sql, args); err != nil {
		return pgconn.CommandTag{}, err
	}
	sql, args = AttemptFrom(ctx).bareStatement(sql, args)
	return p.conn.Exec(ctx, sql, args...)
}

// Acquire takes a pooled connection the caller holds until it releases it. No transaction and no statement
// of the pool runs on that connection afterwards: the pool closes it and opens another. A background step
// that gives it back with ReleaseAsNew, FreeLockAsNew or FreeUnlockAsNew spares the next begin that wait. On the path of a
// request, take AcquireJudged or ReadSnapshot.
func (p *Pool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if err := p.mayLend(ctx, "Acquire"); err != nil {
		return nil, err
	}
	conn, err := p.pgxFor(ctx).Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return lend(conn), nil
}

// AcquireFunc runs fn with a pooled connection, lent as Acquire lends one.
func (p *Pool) AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error {
	if err := p.guard(ctx); err != nil {
		return err
	}
	if err := p.mayLend(ctx, "AcquireFunc"); err != nil {
		return err
	}
	return p.pgxFor(ctx).AcquireFunc(ctx, func(conn *pgxpool.Conn) error { return fn(lend(conn)) })
}

// CopyFrom streams rows into a table on a pooled connection.
func (p *Pool) CopyFrom(
	ctx context.Context,
	table pgx.Identifier,
	columns []string,
	source pgx.CopyFromSource,
) (int64, error) {
	if err := p.guard(ctx); err != nil {
		return 0, err
	}
	if err := p.mayLend(ctx, "CopyFrom"); err != nil {
		return 0, err
	}
	conn, err := checkedConn(ctx, p.pgxFor(ctx))
	if err != nil {
		return 0, err
	}
	defer conn.Release()
	attempt := AttemptFrom(ctx)
	attempt.RecordDurable("a copy on the pool itself wrote")
	count, err := conn.CopyFrom(ctx, table, columns, source)
	attempt.refused(err, AtStatement)
	return count, err
}

// SendBatch runs a batch on a pooled connection. It refuses a statement that begins or ends a
// transaction, but in a batch of reads and locks alone whose first item is begin and whose last is
// commit.
func (p *Pool) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := p.guard(ctx); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if err := refuseBareBatch(batch); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	return p.conn.SendBatch(ctx, AttemptFrom(ctx).bareBatch(batch))
}

// QueueExec queues sql with args into b; its error, wrapped in what as a statement sent alone
// would wrap it, is what b's Close returns when the statement is the first of b's to fail. One
// helper for every caller that pipelines statements, so a batch's statements report their errors
// alike.
func QueueExec(b *pgx.Batch, what, sql string, args ...any) {
	b.Queue(sql, args...).Fn = func(results pgx.BatchResults) error {
		if _, err := results.Exec(); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}
}
