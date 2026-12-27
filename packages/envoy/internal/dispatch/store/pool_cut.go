package store

import (
	"context"
	"errors"
	"fmt"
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

const postMappingQuery = `select count(*) = cardinality($1::text[])
	from pg_catalog.pg_attribute a
	join pg_catalog.pg_class c on c.oid = a.attrelid
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	join unnest($1::text[], $2::text[]) wanted(relation, attribute)
	  on wanted.relation = c.relname and wanted.attribute = a.attname
	where n.nspname = 'public' and c.relkind in ('r', 'p')
	  and a.attnum > 0 and not a.attisdropped`

var (
	postMappingTables  = []string{"message_deliveries", "message_deliveries", "comment_deliveries"}
	postMappingColumns = []string{"comment_target", "comment_attempt", "post_attempt"}
)

func schemaOf(ctx context.Context, tx pgx.Tx, statement asof.Statement) (asof.Schema, error) {
	if !statement.ReadsPosts() {
		return asof.Schema{}, nil
	}
	return cutSchema(ctx, tx)
}

func cutSchema(ctx context.Context, q Queryer) (asof.Schema, error) {
	return asof.SchemaOf(ctx, func() (asof.Schema, error) {
		var mapped bool
		if err := q.QueryRow(ctx, postMappingQuery, postMappingTables, postMappingColumns).Scan(&mapped); err != nil {
			return asof.Schema{}, fmt.Errorf("read the post mapping's column catalog: %w", err)
		}
		return asof.Schema{PostMapping: mapped}, nil
	})
}

// CutSchema is the Schema that the pool binds the statements of ctx's cut to, for a caller whose
// statement holds an expression that depends on it (asof.Schema.CommentHistoryRowsAtCut).
func (p *Pool) CutSchema(ctx context.Context) (asof.Schema, error) {
	if err := p.guard(ctx); err != nil {
		return asof.Schema{}, err
	}
	return cutSchema(ctx, p.pool)
}

func (p *Pool) queryAtCut(ctx context.Context, cut asof.Cut, sql string, args []any) (pgx.Rows, error) {
	statement, err := asof.Parse(sql)
	if err != nil {
		return nil, err
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return nil, err
	}
	rows, err := queryBound(ctx, tx, cut, statement, sql, args)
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
	statement, err := asof.Parse(sql)
	if err != nil {
		return errRow{err: err}
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return errRow{err: err}
	}
	return cutRow{ctx: ctx, row: queryRowBound(ctx, tx, cut, statement, sql, args), tx: tx}
}

func (p *Pool) execAtCut(ctx context.Context, cut asof.Cut, sql string, args []any) (pgconn.CommandTag, error) {
	statement, err := asof.Parse(sql)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer endRead(ctx, tx)
	return execBound(ctx, tx, cut, statement, sql, args)
}

func (p *Pool) sendBatchAtCut(ctx context.Context, cut asof.Cut, batch *pgx.Batch) pgx.BatchResults {
	if batch.Len() == 0 {
		return p.pool.SendBatch(ctx, batch)
	}
	statements, err := parseBatch(batch)
	if err != nil {
		return errBatchResults{err: err}
	}
	tx, err := p.pool.BeginTx(ctx, readAtCut)
	if err != nil {
		return errBatchResults{err: err}
	}
	return &cutBatchResults{ctx: ctx, tx: tx, cut: cut, statements: statements, own: true}
}

func queryBound(ctx context.Context, tx pgx.Tx, cut asof.Cut, statement asof.Statement, sql string, args []any) (pgx.Rows, error) {
	schema, err := schemaOf(ctx, tx, statement)
	if err != nil {
		return nil, err
	}
	bound := statement.Bind(cut, schema)
	return tx.Query(ctx, bound, boundArgs(sql, bound, args)...)
}

func queryRowBound(ctx context.Context, tx pgx.Tx, cut asof.Cut, statement asof.Statement, sql string, args []any) pgx.Row {
	schema, err := schemaOf(ctx, tx, statement)
	if err != nil {
		return errRow{err: err}
	}
	bound := statement.Bind(cut, schema)
	return tx.QueryRow(ctx, bound, boundArgs(sql, bound, args)...)
}

func execBound(ctx context.Context, tx pgx.Tx, cut asof.Cut, statement asof.Statement, sql string, args []any) (pgconn.CommandTag, error) {
	schema, err := schemaOf(ctx, tx, statement)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	bound := statement.Bind(cut, schema)
	return tx.Exec(ctx, bound, boundArgs(sql, bound, args)...)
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
	statement, err := asof.Parse(sql)
	if err != nil {
		return nil, err
	}
	return queryBound(ctx, t.Tx, t.cut, statement, sql, args)
}

func (t *cutTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	statement, err := asof.Parse(sql)
	if err != nil {
		return errRow{err: err}
	}
	return queryRowBound(ctx, t.Tx, t.cut, statement, sql, args)
}

func (t *cutTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	statement, err := asof.Parse(sql)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return execBound(ctx, t.Tx, t.cut, statement, sql, args)
}

func (t *cutTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	statements, err := parseBatch(batch)
	if err != nil {
		return errBatchResults{err: err}
	}
	return &cutBatchResults{ctx: ctx, tx: t.Tx, cut: t.cut, statements: statements}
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
	parsed asof.Statement
	sql    string
	args   []any
	fn     func(pgx.BatchResults) error
}

func parseBatch(batch *pgx.Batch) ([]cutStatement, error) {
	statements := make([]cutStatement, len(batch.QueuedQueries))
	for index, queued := range batch.QueuedQueries {
		parsed, err := asof.Parse(queued.SQL)
		if err != nil {
			return nil, err
		}
		statements[index] = cutStatement{parsed: parsed, sql: queued.SQL, args: queued.Arguments, fn: queued.Fn}
	}
	return statements, nil
}

type cutBatchResults struct {
	ctx        context.Context
	tx         pgx.Tx
	cut        asof.Cut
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
	tag, err := execBound(b.ctx, b.tx, b.cut, statement.parsed, statement.sql, statement.args)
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
	rows, err := queryBound(b.ctx, b.tx, b.cut, statement.parsed, statement.sql, statement.args)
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
