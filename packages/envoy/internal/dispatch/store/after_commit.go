package store

import (
	"context"
	"log/slog"
	"runtime/debug"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
)

// commitHooksKey is where a connection's CustomData keeps what its open transaction added to
// commit hooks (pendingCommit), and hookedKey whether the connection's tracer runs them
// (hookedConnection).
const (
	commitHooksKey = "dispatch.store.commitHooks"
	hookedKey      = "dispatch.store.commitHooks.hooked"
)

// CommitHook is a step that runs once a transaction commits, over the values its statements added
// to it (Add), in the order they were added: once for the transaction, on the committing
// connection and the goroutine that committed, right after Postgres answered the COMMIT and before
// the committer's Commit returns. The connection is then outside any transaction, so a statement
// the step sends runs on its own. A transaction that does not commit runs none of it. A value
// added inside a savepoint that is rolled back still runs with the rest, so a hook's values are
// ones no reader meets unless their own statement committed, as an event's id is (events.id, a
// bigserial no other event takes).
//
// The values are kept on the connection rather than on the transaction a caller holds: a writer is
// handed whatever pgx.Tx its caller opened, on any of this store's pools, through trackedTx,
// cutTx, a pgxpool.Tx or a savepoint, and none of those can be extended, while each runs its
// COMMIT as a statement on its connection, which the connection's tracer sees (commitHooks). So a
// hook runs on every pool opened from the shared pool's configuration, and on none whose
// configuration replaces that tracer. Where a hook's values cannot run, on such a connection or for
// a transaction that commits inside a pipeline, the loss is logged at Warn naming the hook.
//
// The step's error, or its panic, fails no commit, which has already happened: it is logged with
// the hook's name, and the transaction's other hooks still run.
type CommitHook[V any] struct {
	name string
	run  func(ctx context.Context, conn *pgx.Conn, values []V) error
}

// NewCommitHook is the hook that runs run once a transaction commits; name is what a failure of
// run is logged under.
func NewCommitHook[V any](name string, run func(ctx context.Context, conn *pgx.Conn, values []V) error) *CommitHook[V] {
	return &CommitHook[V]{name: name, run: run}
}

// Add adds value to h for the transaction open on conn. On a connection in no transaction it adds
// nothing, since no COMMIT of conn's can be the one value's statement waits on, and a value kept
// there would run in whatever transaction conn served next; on a connection whose tracer runs no
// commit hook it adds nothing either, and the connection's first such Add logs the loss.
func (h *CommitHook[V]) Add(conn *pgx.Conn, value V) {
	if conn.PgConn().TxStatus() == 'I' {
		return
	}
	custom := conn.PgConn().CustomData()
	pending, _ := custom[commitHooksKey].(*pendingCommit)
	if pending == nil {
		if !hookedConnection(conn, h.name) {
			return
		}
		pending = &pendingCommit{}
		custom[commitHooksKey] = pending
	}
	for _, hook := range pending.hooks {
		if added, ok := hook.(*addedValues[V]); ok && added.hook == h {
			added.values = append(added.values, value)
			return
		}
	}
	pending.hooks = append(pending.hooks, &addedValues[V]{hook: h, values: []V{value}})
}

// hookedConnection reports whether conn's tracer runs commit hooks (commitHooks, alone or among a
// multitracer's), read from its configuration once and kept on the connection; the read that finds
// it does not logs that hook's values are lost on conn, and on every later transaction of conn.
func hookedConnection(conn *pgx.Conn, hook string) bool {
	custom := conn.PgConn().CustomData()
	if hooked, ok := custom[hookedKey].(bool); ok {
		return hooked
	}
	hooked := runsCommitHooks(conn.Config().Tracer)
	custom[hookedKey] = hooked
	if !hooked {
		slog.Warn("dispatch: commit hook values are lost: the connection's tracer runs no commit hook, so none of its transactions runs one",
			"hook", hook, "pid", conn.PgConn().PID())
	}
	return hooked
}

// runsCommitHooks reports whether tracer is commitHooks, or a multitracer or a pool's tracer
// (poolTracer) that holds it.
func runsCommitHooks(tracer pgx.QueryTracer) bool {
	switch tracer := tracer.(type) {
	case commitHooks:
		return true
	case *poolTracer:
		return runsCommitHooks(tracer.Tracer)
	case *multitracer.Tracer:
		for _, each := range tracer.QueryTracers {
			if runsCommitHooks(each) {
				return true
			}
		}
	}
	return false
}

// pendingCommit is what one open transaction added to commit hooks: each hook's values, in the
// order of each hook's first Add, and whether a pipeline answered its COMMIT
// (commitHooks.TraceBatchQuery).
type pendingCommit struct {
	hooks           []pendingHook
	pipelineCommits bool
}

// pendingHook is one hook's values on a transaction (addedValues), of whatever type the hook takes.
type pendingHook interface {
	name() string
	count() int
	commit(ctx context.Context, conn *pgx.Conn)
}

type addedValues[V any] struct {
	hook   *CommitHook[V]
	values []V
}

func (a *addedValues[V]) name() string { return a.hook.name }

func (a *addedValues[V]) count() int { return len(a.values) }

func (a *addedValues[V]) commit(ctx context.Context, conn *pgx.Conn) {
	if len(a.values) == 0 {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("dispatch: a commit hook panicked after its transaction committed",
				"hook", a.hook.name, "panic", recovered, "stack", string(debug.Stack()))
		}
	}()
	if err := a.hook.run(ctx, conn, a.values); err != nil {
		slog.Warn("dispatch: a commit hook failed after its transaction committed", "hook", a.hook.name, "error", err)
	}
}

// lostInPipeline logs, naming each hook and its count of values, that a pipeline committed the
// transaction, so none of its hooks ran.
func (p *pendingCommit) lostInPipeline(conn *pgx.Conn) {
	for _, hook := range p.hooks {
		slog.Warn("dispatch: commit hook values are lost: their transaction committed inside a pipeline, where no hook can run a statement",
			"hook", hook.name(), "values", hook.count(), "pid", conn.PgConn().PID())
	}
}

// commitHooks is the tracer that runs a connection's commit hooks (CommitHook) once its COMMIT is
// answered COMMIT, and drops them once its transaction ends any other way: a ROLLBACK, a COMMIT
// Postgres answers ROLLBACK for a transaction a failed statement aborted, or a COMMIT that fails.
// A transaction that ends inside a pipeline runs no hook: Dispatch commits each transaction with
// its own COMMIT statement (pgx.Tx.Commit), and a hook cannot run a statement on a connection
// whose pipeline is still being read; one a pipeline committed logs the hooks it lost.
//
// A connection with no value added costs a read of its CustomData at the end of each statement
// and at each statement of a pipeline. Open installs it on the shared pool's configuration
// (withCommitHooks), last, so a request's line times the COMMIT apart from what its hooks send;
// every pool opened from a copy of that configuration has it too.
type commitHooks struct{}

// withCommitHooks returns tracer with commitHooks after it: commitHooks alone when tracer is nil,
// otherwise both through pgx's multitracer.
func withCommitHooks(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return commitHooks{}
	}
	return multitracer.New(tracer, commitHooks{})
}

func pendingOn(conn *pgx.Conn) *pendingCommit {
	pending, _ := conn.PgConn().CustomData()[commitHooksKey].(*pendingCommit)
	return pending
}

// TraceQueryStart implements pgx.QueryTracer.
func (commitHooks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

// TraceQueryEnd implements pgx.QueryTracer. The hooks get the commit's context without its
// cancellation: a caller cancelling once Commit returns must not close the connection under a
// statement a hook sends for a commit that stands.
func (commitHooks) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	pending := pendingOn(conn)
	if pending == nil {
		return
	}
	if data.Err == nil && data.CommandTag.String() == "COMMIT" {
		delete(conn.PgConn().CustomData(), commitHooksKey)
		ctx = context.WithoutCancel(ctx)
		for _, hook := range pending.hooks {
			hook.commit(ctx, conn)
		}
		return
	}
	if conn.PgConn().TxStatus() == 'I' {
		delete(conn.PgConn().CustomData(), commitHooksKey)
	}
}

// TraceBatchStart implements pgx.BatchTracer.
func (commitHooks) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

// TraceBatchQuery implements pgx.BatchTracer: a COMMIT a pipeline answered.
func (commitHooks) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if pending := pendingOn(conn); pending != nil && data.Err == nil && data.CommandTag.String() == "COMMIT" {
		pending.pipelineCommits = true
	}
}

// TraceBatchEnd implements pgx.BatchTracer: a pipeline that ended its transaction drops its hooks,
// and logs them where it committed.
func (commitHooks) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	if pending := pendingOn(conn); pending != nil && conn.PgConn().TxStatus() == 'I' {
		delete(conn.PgConn().CustomData(), commitHooksKey)
		if pending.pipelineCommits {
			pending.lostInPipeline(conn)
		}
	}
}
