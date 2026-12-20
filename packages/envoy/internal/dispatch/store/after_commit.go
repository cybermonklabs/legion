package store

import (
	"context"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
)

// commitHooksKey is where a connection's CustomData keeps what its open transaction added to
// commit hooks (pendingCommit).
const commitHooksKey = "dispatch.store.commitHooks"

// CommitHook is a step that runs once a transaction commits, over the values its statements added
// to it (Add), in the order they were added: once for the transaction, on the committing
// connection and the goroutine that committed, right after Postgres answered the COMMIT and before
// the committer's Commit returns. The connection is then outside any transaction, so a statement
// the step sends runs on its own. A transaction that does not commit runs none of it, and a
// savepoint rolled back takes off the values added since it was set.
//
// The values are kept on the connection rather than on the transaction a caller holds: a writer is
// handed whatever pgx.Tx its caller opened, on any of this store's pools, through trackedTx,
// cutTx, a pgxpool.Tx or a savepoint, and none of those can be extended, while each runs its
// COMMIT as a statement on its connection, which the connection's tracer sees (commitHooks). So a
// hook runs on every pool opened from the shared pool's configuration, and on none whose
// configuration replaces that tracer: storetest.Traced, storetest.TracedStore and
// storetest.LinkedStore install a tracer of their own.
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
// there would run in whatever transaction conn served next.
func (h *CommitHook[V]) Add(conn *pgx.Conn, value V) {
	if conn.PgConn().TxStatus() == 'I' {
		return
	}
	custom := conn.PgConn().CustomData()
	pending, _ := custom[commitHooksKey].(*pendingCommit)
	if pending == nil {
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

// pendingCommit is what one open transaction added to commit hooks: each hook's values, in the
// order of each hook's first Add, the savepoints set since its first Add, and the text of the
// statement the connection is running, which names a savepoint (commitHooks.TraceQueryStart).
type pendingCommit struct {
	hooks      []pendingHook
	savepoints []savepointMark
	statement  string
}

// pendingHook is one hook's values on a transaction (addedValues), of whatever type the hook takes.
type pendingHook interface {
	count() int
	keep(count int)
	commit(ctx context.Context, conn *pgx.Conn)
}

type addedValues[V any] struct {
	hook   *CommitHook[V]
	values []V
}

func (a *addedValues[V]) count() int { return len(a.values) }

func (a *addedValues[V]) keep(count int) {
	clear(a.values[count:])
	a.values = a.values[:count]
}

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

// savepointMark is a savepoint the transaction set, by the name Postgres keeps it under, and how
// many values each hook held then, a hook first added later holding none.
type savepointMark struct {
	name   string
	counts []int
}

// savepointSet keeps the savepoint name as set now.
func (p *pendingCommit) savepointSet(name string) {
	counts := make([]int, len(p.hooks))
	for index, hook := range p.hooks {
		counts[index] = hook.count()
	}
	p.savepoints = append(p.savepoints, savepointMark{name: name, counts: counts})
}

// rolledBackTo takes off every value added since savepoint name was set, and every savepoint set
// after it; Postgres keeps name itself. A name set before the transaction's first Add, which no
// mark holds, takes off every value.
func (p *pendingCommit) rolledBackTo(name string) {
	for index := len(p.savepoints) - 1; index >= 0; index-- {
		mark := p.savepoints[index]
		if mark.name != name {
			continue
		}
		for hookIndex, hook := range p.hooks {
			if hookIndex < len(mark.counts) {
				hook.keep(mark.counts[hookIndex])
			} else {
				hook.keep(0)
			}
		}
		p.savepoints = p.savepoints[:index+1]
		return
	}
	for _, hook := range p.hooks {
		hook.keep(0)
	}
	p.savepoints = p.savepoints[:0]
}

// released forgets savepoint name and every savepoint set after it, which Postgres releases with
// it, keeping their values; a name no mark holds was set before every mark.
func (p *pendingCommit) released(name string) {
	for index := len(p.savepoints) - 1; index >= 0; index-- {
		if p.savepoints[index].name == name {
			p.savepoints = p.savepoints[:index]
			return
		}
	}
	p.savepoints = p.savepoints[:0]
}

// ended applies one statement that succeeded with tag to the transaction's savepoints: a
// SAVEPOINT, a RELEASE, or a ROLLBACK TO, each read off statement, the text it ran.
func (p *pendingCommit) ended(tag, statement string) {
	switch tag {
	case "SAVEPOINT", "RELEASE", "ROLLBACK":
	default:
		return
	}
	name, ok := savepointNamed(statement)
	if !ok {
		return
	}
	switch tag {
	case "SAVEPOINT":
		p.savepointSet(name)
	case "RELEASE":
		p.released(name)
	default:
		p.rolledBackTo(name)
	}
}

// savepointNamed is the savepoint a SAVEPOINT, RELEASE [SAVEPOINT] or ROLLBACK [WORK |
// TRANSACTION] TO [SAVEPOINT] statement names, folded to lower case as Postgres folds a name not
// quoted, and false for a statement that names none: a ROLLBACK of the whole transaction.
func savepointNamed(statement string) (string, bool) {
	words := strings.Fields(strings.TrimRight(strings.TrimSpace(statement), "; \t\n"))
	if len(words) < 2 {
		return "", false
	}
	if strings.EqualFold(words[0], "rollback") && !slices.ContainsFunc(words[1:], isTo) {
		return "", false
	}
	name := words[len(words)-1]
	if unquoted, quoted := strings.CutPrefix(name, `"`); quoted {
		return strings.TrimSuffix(unquoted, `"`), true
	}
	return strings.ToLower(name), true
}

func isTo(word string) bool { return strings.EqualFold(word, "to") }

// commitHooks is the tracer that runs a connection's commit hooks (CommitHook) once its COMMIT is
// answered COMMIT, and drops them once its transaction ends any other way: a ROLLBACK, a COMMIT
// Postgres answers ROLLBACK for a transaction a failed statement aborted, or a COMMIT that fails.
// It follows the savepoints a transaction sets, releases and rolls back to, by statement or in a
// pipeline, from the moment its first value is added. A transaction that ends inside a pipeline
// runs no hook: Dispatch commits each transaction with its own COMMIT statement (pgx.Tx.Commit),
// and a hook cannot run a statement on a connection whose pipeline is still being read.
//
// A connection with no value added costs a read of its CustomData at the start and the end of
// each statement and at each statement of a pipeline. Open installs it on the shared pool's
// configuration (withCommitHooks), last, so a request's line times the COMMIT apart from what its
// hooks send; every pool opened from a copy of that configuration has it too.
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
func (commitHooks) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if pending := pendingOn(conn); pending != nil {
		pending.statement = data.SQL
	}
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
	statement := pending.statement
	pending.statement = ""
	tag := data.CommandTag.String()
	if data.Err == nil && tag == "COMMIT" {
		delete(conn.PgConn().CustomData(), commitHooksKey)
		ctx = context.WithoutCancel(ctx)
		for _, hook := range pending.hooks {
			hook.commit(ctx, conn)
		}
		return
	}
	if conn.PgConn().TxStatus() == 'I' {
		delete(conn.PgConn().CustomData(), commitHooksKey)
		return
	}
	if data.Err == nil {
		pending.ended(tag, statement)
	}
}

// TraceBatchStart implements pgx.BatchTracer.
func (commitHooks) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

// TraceBatchQuery implements pgx.BatchTracer: a savepoint set, released or rolled back to inside
// a pipeline.
func (commitHooks) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if pending := pendingOn(conn); pending != nil && data.Err == nil {
		pending.ended(data.CommandTag.String(), data.SQL)
	}
}

// TraceBatchEnd implements pgx.BatchTracer: a pipeline that ended its transaction drops its hooks.
func (commitHooks) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	if pendingOn(conn) != nil && conn.PgConn().TxStatus() == 'I' {
		delete(conn.PgConn().CustomData(), commitHooksKey)
	}
}
