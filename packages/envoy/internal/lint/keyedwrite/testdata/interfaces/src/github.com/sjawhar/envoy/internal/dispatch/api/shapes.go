package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) postShapes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, _ := s.pool.Begin(ctx)
	_ = relay(ctx, s.pool)
	_ = relay(ctx, tx)
	_ = s.localReceiver(ctx)
	_ = reassigning(ctx, tx, s.pool)
	pooled, inTx := wrapped{s.pool}, held{tx}
	_ = writeWrapped(ctx, pooled)
	_ = writeHeld(ctx, inTx)
	_ = sendSQL(ctx, s.pool, "update named set n = 1")
	_ = sendSQL(ctx, s.pool, "select n from named") // allowed: a read named for a statement sent on the pool
	_ = sendSQL(ctx, tx, "delete from named")       // allowed: a write named for a statement sent on a transaction
	_ = forwardSQL(ctx, s.pool, "delete from forwarded")
	_ = rewrites(ctx, s.pool, "select 1")
	keep(lockAll)
	_ = withLock(ctx, tx, lockRow)
	lock := lockViaVariable
	_ = runOnPool(ctx, s.pool, lock)
	_ = runOnPool(ctx, s.pool, lockGeneric[int])
	_ = commitsItself(ctx, tx)
	_ = batch(ctx, s.pool)
}

// relay hands the queryer it is handed on to record: the path is followed to relay's callers,
// one of which hands it the pool and one a transaction.
func relay(ctx context.Context, q queryer) error { return record(ctx, q) }

func record(ctx context.Context, q queryer) error {
	return q.Exec(ctx, "insert into relayed (id) values ($1)")
}

// localReceiver sends on a queryer it holds in a local, which may be the pool.
func (s *server) localReceiver(ctx context.Context) error {
	var q queryer = s.pool
	return q.Exec(ctx, "delete from locals where id = $1")
}

// reassigning sends on its parameter after assigning it, so not on what its caller passes.
func reassigning(ctx context.Context, q queryer, other queryer) error {
	q = other
	return q.Exec(ctx, "update reassigned set n = n + 1")
}

// wrapped embeds the pool, and has no Commit: handed down, it may be the pool. held embeds a
// transaction, and has its Commit: handed down, it runs the statement inside itself.
type (
	wrapped struct{ *store.Pool }
	held    struct{ pgx.Tx }
)

func writeWrapped(ctx context.Context, q queryer) error {
	return q.Exec(ctx, "update wrapped set n = 1")
}

func writeHeld(ctx context.Context, q queryer) error {
	return q.Exec(ctx, "update held set n = 1") // allowed: its one caller hands it a struct that embeds a transaction
}

// sendSQL sends the SQL its caller names, which the rule reads at each caller; forwardSQL hands
// its own on.
func sendSQL(ctx context.Context, q queryer, sql string) error { return q.Exec(ctx, sql) }

func forwardSQL(ctx context.Context, q queryer, sql string) error { return sendSQL(ctx, q, sql) }

// rewrites assigns its SQL before sending it, so the SQL is judged where it is sent.
func rewrites(ctx context.Context, q queryer, sql string) error {
	sql = strings.TrimSpace(sql)
	return q.Exec(ctx, sql)
}

// keep stores the lock it is handed, which the rule cannot follow to a call: lockAll's statement
// is judged where it is sent.
var saved func(context.Context, queryer) error

func keep(lock func(context.Context, queryer) error) { saved = lock }

func lockAll(ctx context.Context, q queryer) error {
	return q.Exec(ctx, "update locks set n = n + 1")
}

// withLock calls the lock it is handed on its transaction, which the rule follows to that call.
func withLock(ctx context.Context, tx pgx.Tx, lock func(context.Context, queryer) error) error {
	return lock(ctx, tx)
}

func lockRow(ctx context.Context, q queryer) error {
	return q.Exec(ctx, "update rows set locked = true") // allowed: handed to withLock, which calls it on its transaction
}

// runOnPool calls the lock it is handed on the queryer it is handed, which its caller makes the
// pool: lockViaVariable, handed in a variable, and lockGeneric, instantiated, are both run there.
func runOnPool(ctx context.Context, q queryer, lock func(context.Context, queryer) error) error {
	return lock(ctx, q)
}

func lockViaVariable(ctx context.Context, q queryer) error {
	return q.Exec(ctx, "update rows set locked = false")
}

func lockGeneric[T any](ctx context.Context, q queryer) error {
	return q.Exec(ctx, "update generic set n = 1")
}

// txLike has a Commit, so a statement sent on it runs inside the transaction it is.
type txLike interface {
	Exec(ctx context.Context, sql string, args ...any) error
	Commit(ctx context.Context) error
}

func commitsItself(ctx context.Context, t txLike) error {
	return t.Exec(ctx, "delete from committed") // allowed: an interface with a Commit runs the statement inside itself
}

func batch(ctx context.Context, q queryer) error {
	return q.SendBatch(ctx, nil) // allowed: a batch sent through an interface is outside the rule
}
