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
	observeOwnerStatement   func(ctx context.Context, rule OwnerRule, sql string)
)

// ObserveRequestStatementsForTest gives observe each statement that a request pool opened after this call sends as
// RequestRole, just before it is sent: each member of a batch and each statement of a transaction, with its text as it
// goes to the database and its arguments. It leaves out what runs as the owner and the SQL that the store adds itself.
// The arguments are the caller's data; an observer decides whether and where to retain them.
// A test process calls it once, before it opens a pool. With no observer a pool sends its statements unwrapped.
func ObserveRequestStatementsForTest(observe func(ctx context.Context, sql string, args []any)) {
	observeRequestStatement = observe
}

// ObserveOwnerStatementsForTest gives observe each statement that a request sends as the tables' owner, with the rule that lets
// it. The server's own work is no owner operation and is left out. A test process calls it once, before it opens a pool.
func ObserveOwnerStatementsForTest(observe func(ctx context.Context, rule OwnerRule, sql string)) {
	observeOwnerStatement = observe
}

func noteOwnerStatement(ctx context.Context, rule OwnerRule, sql string) {
	if observeOwnerStatement != nil {
		observeOwnerStatement(ctx, rule, sql)
	}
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

type observedTx struct {
	pgx.Tx
	observe         func(ctx context.Context, sql string, args []any)
	role            *txRole
	switchedToOwner bool
}

func (r *requestPart) observed(tx pgx.Tx, role *txRole) pgx.Tx {
	if r.observe == nil {
		return tx
	}
	return &observedTx{Tx: tx, observe: r.observe, role: role}
}

func (t *observedTx) see(ctx context.Context, sql string, args []any) {
	switch {
	case sql == switchToOwnerSQL:
		t.switchedToOwner = true
	case sql == switchBackSQL:
		t.switchedToOwner = false
	case t.role != nil && t.role.asOwner:
		noteOwnerStatement(ctx, t.role.rule, sql)
	case t.switchedToOwner, slices.Contains(roleStatements, sql):
	default:
		t.observe(ctx, sql, args)
	}
}

func (t *observedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &observedTx{Tx: savepoint, observe: t.observe, role: t.role, switchedToOwner: t.switchedToOwner}, nil
}

func (t *observedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.see(ctx, sql, args)
	return t.Tx.Query(ctx, sql, args...)
}

func (t *observedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.see(ctx, sql, args)
	return t.Tx.QueryRow(ctx, sql, args...)
}

func (t *observedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.see(ctx, sql, args)
	return t.Tx.Exec(ctx, sql, args...)
}

func (t *observedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, query := range batch.QueuedQueries {
		t.see(ctx, query.SQL, query.Arguments)
	}
	return t.Tx.SendBatch(ctx, batch)
}
