package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const requestPoolName = "request"

type requestPart struct {
	system *Pool
	form   settingsForm
}

// IsRequest reports whether p enforces request-local viewer state.
func (p *Pool) IsRequest() bool { return p.request != nil }

func (p *Pool) refuseOnRequest(what string) error {
	if p.request == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", what, ErrRequestPoolRefuses)
}

type ownerStatementKey struct{}

func (p *Pool) routeStatement(ctx context.Context, sql string) (*Pool, *viewerSettings, error) {
	target, settings, err := p.route(ctx)
	if err == nil && settings != nil {
		err = requireStatementRules(ctx, sql)
	}
	return target, settings, err
}

func (p *Pool) route(ctx context.Context) (*Pool, *viewerSettings, error) {
	if p.request == nil {
		return p, nil, nil
	}
	carried, _ := ctx.Value(scopeKey{}).(*scope)
	if carried == nil {
		return nil, nil, ErrNoViewer
	}
	if carried.system {
		return p.request.system, nil, nil
	}
	if carried.viewer == nil {
		return nil, nil, ErrNoViewer
	}
	viewer, err := carried.viewer(ctx)
	if err != nil {
		return nil, nil, err
	}
	if viewer == nil {
		return nil, nil, ErrNoViewer
	}
	form := p.request.form
	if ctx.Value(ownerStatementKey{}) != nil && form == asRequestRole {
		form = asOwner
	}
	return p, &viewerSettings{PreparedViewer: viewer, form: form}, nil
}

func (p *Pool) routeTransaction(ctx context.Context, options pgx.TxOptions) (*Pool, *viewerSettings, TransactionViewerSource, error) {
	source, _ := ctx.Value(transactionViewerSourceKey{}).(TransactionViewerSource)
	carried, _ := ctx.Value(scopeKey{}).(*scope)
	oneSnapshot := options.IsoLevel == pgx.RepeatableRead || options.IsoLevel == pgx.Serializable
	if p.request != nil && oneSnapshot && carried != nil && !carried.system {
		if source != nil {
			return p, &viewerSettings{PreparedViewer: closedViewer, form: p.request.form}, source, nil
		}
		if !carried.fixed {
			return nil, nil, nil, ErrNoTransactionViewer
		}
	}
	target, viewer, err := p.route(ctx)
	if viewer == nil {
		source = nil
	}
	return target, viewer, source, err
}

var closedViewer, _ = Prepare(Viewer{})

func (s *transactionState) runUnder(viewer *viewerSettings) {
	if viewer == nil {
		return
	}
	s.viewed = true
	if viewer.form == asRequestRole {
		s.role = &txRole{}
	}
}

func (t *classedTx) takeViewer(ctx context.Context, options pgx.TxOptions, installed *viewerSettings, source TransactionViewerSource) error {
	if source != nil {
		if err := t.resolveViewer(ctx, options, installed, source); err != nil {
			return fmt.Errorf("store: resolve the transaction viewer: %w", err)
		}
	}
	_, err := observeRequestViewer(ctx, t, beginText(options))
	return err
}

func (t *classedTx) resolveViewer(ctx context.Context, options pgx.TxOptions, installed *viewerSettings, source TransactionViewerSource) error {
	viewerContext, viewer, err := source(ctx, t, options)
	if err != nil {
		return err
	}
	if viewerContext == nil {
		return errors.New("store: the transaction viewer source returned no context")
	}
	if viewer == nil {
		return ErrNoViewer
	}
	if err := errors.Join(ctx.Err(), viewerContext.Err()); err != nil {
		return err
	}
	if viewer != installed.PreparedViewer {
		started := time.Now()
		err := installViewer(ctx, t, &viewerSettings{PreparedViewer: viewer, form: installed.form})
		accesslog.TimingOf(ctx).AddAccessCheck(time.Since(started))
		if err != nil {
			return err
		}
	}
	t.state.viewerContext = viewerContext
	return nil
}

// CallersStatements excludes SQL that the store adds for viewer installation and owner-role switching.
func CallersStatements(batch *pgx.Batch) ([]*pgx.QueuedQuery, bool) {
	added := func(query *pgx.QueuedQuery) bool { return slices.Contains(roleStatements, query.SQL) }
	if !slices.ContainsFunc(batch.QueuedQueries, added) {
		return batch.QueuedQueries, false
	}
	return slices.DeleteFunc(slices.Clone(batch.QueuedQueries), added), true
}

var roleStatements = slices.Concat(settingsSQL[:], []string{switchToOwnerSQL, switchBackSQL}, observerStatements())

func (p *Pool) sendViewed(ctx context.Context, settings *viewerSettings, queued []*pgx.QueuedQuery) (pgx.BatchResults, error) {
	observation, readObservation := observeViewedBatch(ctx, queued[0].SQL)
	batch := &pgx.Batch{QueuedQueries: slices.Concat([]*pgx.QueuedQuery{settings.statement()}, observation, queued)}
	conn, err := checkedConn(ctx, p.pool)
	if err != nil {
		return nil, err
	}
	results := heldResults{BatchResults: refusingResults(conn.SendBatch(ctx, batch)), release: conn.Release}
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, err
	}
	return readObservation(results)
}

type viewedStatement interface {
	Query() (pgx.Rows, error)
	Exec() (pgconn.CommandTag, error)
}

type viewedStatementEnd func(error) error

func (p *Pool) startViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) (viewedStatement, viewedStatementEnd, error) {
	if queues(args) {
		results, err := p.sendViewed(ctx, settings, []*pgx.QueuedQuery{{SQL: sql, Arguments: args}})
		if err != nil {
			return nil, nil, err
		}
		return results, func(error) error { return results.Close() }, nil
	}
	tx, err := p.beginStatement(ctx, pgx.TxOptions{}, settings, sql)
	if err != nil {
		return nil, nil, err
	}
	return txStatement{ctx: ctx, tx: tx, sql: sql, args: args}, func(failed error) error { return endStatement(ctx, tx, failed) }, nil
}

func (p *Pool) beginStatement(ctx context.Context, options pgx.TxOptions, viewer *viewerSettings, sql string) (pgx.Tx, error) {
	conn, err := checkedConn(ctx, p.pool)
	if err != nil {
		return nil, err
	}
	state := &transactionState{readOnly: options.AccessMode == pgx.ReadOnly, release: func() {}}
	state.runUnder(viewer)
	tx, err := beginOn(ctx, conn, BeginOptions{TxOptions: options}.begins(viewer), state)
	if err != nil || viewer == nil {
		return tx, err
	}
	return observeRequestViewer(ctx, tx, sql)
}

func queues(args []any) bool {
	for _, arg := range args {
		switch arg.(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			return false
		case pgx.QueryRewriter:
			continue
		}
		return true
	}
	return true
}

type txStatement struct {
	ctx  context.Context
	tx   pgx.Tx
	sql  string
	args []any
}

func (s txStatement) Query() (pgx.Rows, error)         { return s.tx.Query(s.ctx, s.sql, s.args...) }
func (s txStatement) Exec() (pgconn.CommandTag, error) { return s.tx.Exec(s.ctx, s.sql, s.args...) }

const statementCommitTimeout = 5 * time.Second

func endStatement(ctx context.Context, tx pgx.Tx, failed error) error {
	if failed != nil {
		RollbackDetached(ctx, tx)
		return failed
	}
	commit, cancel := context.WithTimeout(ctx, statementCommitTimeout)
	defer cancel()
	return tx.Commit(commit)
}

func (p *Pool) queryViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) (pgx.Rows, error) {
	statement, end, err := p.startViewed(ctx, settings, sql, args)
	if err != nil {
		return nil, err
	}
	rows, err := statement.Query()
	if err != nil {
		_ = end(err)
		return nil, err
	}
	return &viewedRows{Rows: rows, end: end}, nil
}

type viewedRows struct {
	pgx.Rows
	end   viewedStatementEnd
	ended bool
	err   error
}

func (r *viewedRows) finish() {
	if r.ended {
		return
	}
	r.ended = true
	r.Rows.Close()
	r.err = r.end(r.Rows.Err())
}
func (r *viewedRows) Close() { r.finish() }
func (r *viewedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.finish()
	return false
}
func (r *viewedRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.finish()
	}
	return err
}
func (r *viewedRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.finish()
	}
	return values, err
}
func (r *viewedRows) Err() error {
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.err
}

func (p *Pool) queryRowViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) pgx.Row {
	rows, err := p.queryViewed(ctx, settings, sql, args)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return batchRow{rows: rows}
}

func (p *Pool) execViewed(ctx context.Context, settings *viewerSettings, sql string, args []any) (pgconn.CommandTag, error) {
	statement, end, err := p.startViewed(ctx, settings, sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := statement.Exec()
	if err := end(err); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

func (p *Pool) sendBatchViewed(ctx context.Context, settings *viewerSettings, batch *pgx.Batch) pgx.BatchResults {
	if err := requireBatchRules(ctx, batch); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if batch.Len() == 0 {
		return &unnamedResults{}
	}
	results, err := p.sendViewed(ctx, settings, batch.QueuedQueries)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	return results
}
