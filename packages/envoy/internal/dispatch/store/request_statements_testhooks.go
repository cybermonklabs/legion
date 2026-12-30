//go:build testhooks

package store

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	observeRequestStatement func(ctx context.Context, sql string, args []any)
	observeMountedRoute     func(route string)
)

// ObserveRequestStatementsForTest gives observe each statement that a request pool opened after this call sends as
// RequestRole, just before it is sent: each member of a batch and each statement of a transaction, with its text as it
// goes to the database and its arguments. It leaves out what runs as the owner and the SQL that the store adds itself.
// The arguments are the caller's data; an observer decides whether and where to retain them.
// A test process calls it once, before it opens a pool. With no observer a pool sends its statements unwrapped.
func ObserveRequestStatementsForTest(observe func(ctx context.Context, sql string, args []any)) {
	observeRequestStatement = observe
}

// ObserveMountedRoutesForTest gives observe the name of each route that a server mounts after this call, under the
// name that RouteOf answers for its requests. A test process calls it once, before it mounts a server.
func ObserveMountedRoutesForTest(observe func(route string)) { observeMountedRoute = observe }

// NoteMountedRoute tells a test process's observer that a server mounted route. A process with no observer does nothing.
func NoteMountedRoute(route string) {
	if observeMountedRoute != nil {
		observeMountedRoute(route)
	}
}

type txObserver struct {
	observe         func(ctx context.Context, sql string, args []any)
	role            *txRole
	switchedToOwner bool
}

type observedTx struct {
	pgx.Tx
	observer txObserver
}

type requestObservation struct {
	observe func(ctx context.Context, sql string, args []any)
}

func newRequestObservation() requestObservation {
	return requestObservation{observe: observeRequestStatement}
}

func (r requestObservation) observer(settings *viewerSettings, role *txRole) txObserver {
	if settings.form != asRequestRole {
		return txObserver{}
	}
	return txObserver{observe: r.observe, role: role}
}

func (r requestObservation) observed(tx pgx.Tx, settings *viewerSettings) pgx.Tx {
	if r.observe == nil {
		return tx
	}
	return &observedTx{Tx: tx, observer: r.observer(settings, nil)}
}

func (r requestObservation) observeBatch(ctx context.Context, settings *viewerSettings, queued []*pgx.QueuedQuery) {
	if r.observe == nil || settings.form != asRequestRole {
		return
	}
	for _, query := range queued {
		r.observe(ctx, query.SQL, query.Arguments)
	}
}

func (o *txObserver) see(ctx context.Context, sql string, args []any) {
	switch {
	case o.observe == nil:
	case sql == switchToOwnerSQL:
		o.switchedToOwner = true
	case sql == switchBackSQL:
		o.switchedToOwner = false
	case o.switchedToOwner, o.role != nil && o.role.asOwner, slices.Contains(roleStatements, sql):
	default:
		o.observe(ctx, sql, args)
	}
}

func (o *txObserver) seeBatch(ctx context.Context, batch *pgx.Batch) {
	for _, query := range batch.QueuedQueries {
		o.see(ctx, query.SQL, query.Arguments)
	}
}

func seenBatch(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) *pgx.Batch {
	if request := requestTxOf(tx); request != nil {
		request.observer.seeBatch(ctx, batch)
	}
	return batch
}

func (t *observedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.observer.see(ctx, sql, args)
	return t.Tx.Query(ctx, sql, args...)
}

func (t *observedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.observer.see(ctx, sql, args)
	return t.Tx.QueryRow(ctx, sql, args...)
}

func (t *observedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.observer.see(ctx, sql, args)
	return t.Tx.Exec(ctx, sql, args...)
}

func (t *observedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	t.observer.seeBatch(ctx, batch)
	return t.Tx.SendBatch(ctx, batch)
}
