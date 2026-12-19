package storetest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reopenedPool opens a second pool on pool's database, from the configuration pool was opened
// with and whatever change configure makes to a copy of it, and closes it after t ends
// (closeThroughTheSharedWait). The production pool is built in store.Open and is not a seam a test
// may configure, so every test that needs a pool of its own shape opens it here: Traced, Reopened,
// SingleConnection and SecondProcess.
func reopenedPool(t testing.TB, pool *store.Pool, configure func(*pgxpool.Config)) *store.Pool {
	t.Helper()
	config := pool.Config()
	configure(config)
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a second pool on the same database: %v", err)
	}
	reopened := store.NewPool(opened)
	closeThroughTheSharedWait(t, "a second pool on the test's database", reopened)
	return reopened
}

// Reopened is a store on database's own database whose pool reopenedPool opens with configure's
// change to its configuration. The store ends the settings restore and the lock-holder diagnosis
// of its migrations at t's give-up (withTestDeadline).
func Reopened(t testing.TB, database *store.Store, configure func(*pgxpool.Config)) *store.Store {
	t.Helper()
	return withTestDeadline(t, &store.Store{Pool: reopenedPool(t, database.Pool, configure)})
}

// SingleConnection is a Reopened store of one connection, which every read on it takes, so a test
// reads one connection's own state - the statements it has prepared (pg_prepared_statements) - as
// the reads it drives leave it.
func SingleConnection(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
	})
}

// Traced opens a pool on pool's database whose every statement tracer sees, with params set on
// each of its connections, closed after t ends. The lease and listener connections opened from its
// configuration (store.Pool.Leases, store.Pool.Listener) are traced too. Only the code under test
// is given it, so everything tracer sees is that code's. pgx reports one query start per statement
// sent on its own and one batch start per batch, whatever that batch holds, so a tracer that also
// implements pgx.BatchTracer counts a read's round trips.
func Traced(t testing.TB, pool *store.Pool, tracer pgx.QueryTracer, params map[string]string) *store.Pool {
	t.Helper()
	return reopenedPool(t, pool, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = tracer
		for name, value := range params {
			config.ConnConfig.RuntimeParams[name] = value
		}
	})
}

// StatementCounter counts every statement started on the pool it traces (Traced).
type StatementCounter struct{ count atomic.Int64 }

func (c *StatementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.count.Add(1)
	return ctx
}

func (c *StatementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Count is how many statements c has counted.
func (c *StatementCounter) Count() int64 {
	return c.count.Load()
}

// AwaitQuiet waits until counter has counted no statement for quiet, failing once within passes.
// Rows not yet moved to the shared wait still use this; AwaitQuietBecause is the form a moved row
// calls, and this goes with its last caller.
func AwaitQuiet(t testing.TB, counter *StatementCounter, quiet, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	last, since := counter.Count(), time.Now()
	for time.Since(since) < quiet {
		if time.Now().After(deadline) {
			t.Fatalf("statements did not stop for %v within %v", quiet, within)
		}
		time.Sleep(20 * time.Millisecond)
		if n := counter.Count(); n != last {
			last, since = n, time.Now()
		}
	}
}

// AwaitQuietBecause waits, through the shared wait, until counter has counted no statement over a
// span of quiet: a span held for why, as testwait.Span holds one, which says why neither the state
// the code leaves, synctest.Wait nor a later action's effect shows the code at rest instead. Its
// one bound is the shared wait's, and its failure names the last count it read.
func AwaitQuietBecause(t testing.TB, counter *StatementCounter, quiet time.Duration, why string) {
	t.Helper()
	if strings.TrimSpace(why) == "" {
		t.Fatal("storetest.AwaitQuietBecause needs a why: say which of the state, synctest.Wait and a later action's effect does not reach the code")
	}
	last, since := counter.Count(), time.Now()
	testwait.Until(t, fmt.Sprintf("the statements counted to stop for %v (%s)", quiet, why), func() (int64, bool) {
		if n := counter.Count(); n != last {
			last, since = n, time.Now()
		}
		return last, time.Since(since) >= quiet
	})
}

// RequireNoStatements fails if counter counts any statement over window.
// Rows not yet moved to the shared wait still use this; RequireNoStatementsBecause is the form a
// moved row calls, and this goes with its last caller.
func RequireNoStatements(t testing.TB, counter *StatementCounter, window time.Duration, what string) {
	t.Helper()
	before := counter.Count()
	time.Sleep(window)
	if made := counter.Count() - before; made != 0 {
		t.Errorf("%s: %d statements over %v, want none", what, made, window)
	}
}

// RequireNoStatementsBecause fails if counter counts any statement over a span of window, a
// testwait.Span held for why, which says why neither the state the code leaves, synctest.Wait nor
// a later action's effect proves the absence instead.
func RequireNoStatementsBecause(t testing.TB, counter *StatementCounter, window time.Duration, what, why string) {
	t.Helper()
	before := counter.Count()
	testwait.Span(t, window, why)
	if made := counter.Count() - before; made != 0 {
		t.Errorf("%s: %d statements over %v, want none", what, made, window)
	}
}

// StatementRecorder records the SQL of every statement run on the pool it traces (Traced).
type StatementRecorder struct {
	mu  sync.Mutex
	sql []string
}

func (r *StatementRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.sql = append(r.sql, data.SQL)
	r.mu.Unlock()
	return ctx
}

func (r *StatementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Statements is the SQL of every statement r has recorded, in the order they started.
func (r *StatementRecorder) Statements() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sql...)
}

// CommitBetweenReads runs the commit it was armed with, once, the moment the first statement
// naming one of its tables ends on the pool it traces (Traced), and holds every other statement
// naming one of them from starting until that commit has returned: a commit landing between a
// reader's statements on those tables, whether they run in turn or side by side, made without
// timing. The commit runs on a pool it does not trace, since a statement of its own naming one of
// the tables would wait for it.
type CommitBetweenReads struct {
	tables   []string
	mu       sync.Mutex
	commit   func()
	inFlight bool
	done     chan struct{}
	fired    bool
}

// NewCommitBetweenReads is a CommitBetweenReads on the statements whose SQL names one of tables.
func NewCommitBetweenReads(tables ...string) *CommitBetweenReads {
	return &CommitBetweenReads{tables: tables}
}

// commitsAtEnd marks the context of the statement whose end runs the armed commit.
type commitsAtEnd struct{}

func (c *CommitBetweenReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !slices.ContainsFunc(c.tables, func(table string) bool { return strings.Contains(data.SQL, table) }) {
		return ctx
	}
	c.mu.Lock()
	if c.commit == nil {
		c.mu.Unlock()
		return ctx
	}
	if c.inFlight {
		done := c.done
		c.mu.Unlock()
		<-done
		return ctx
	}
	c.inFlight = true
	c.mu.Unlock()
	return context.WithValue(ctx, commitsAtEnd{}, true)
}

func (c *CommitBetweenReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(commitsAtEnd{}) == nil {
		return
	}
	c.mu.Lock()
	commit, done := c.commit, c.done
	c.mu.Unlock()
	commit()
	c.mu.Lock()
	c.commit, c.inFlight, c.fired = nil, false, true
	c.mu.Unlock()
	close(done)
}

// Arm sets the commit the next statement naming one of the tables ends with.
func (c *CommitBetweenReads) Arm(commit func()) {
	c.mu.Lock()
	c.commit, c.done, c.fired = commit, make(chan struct{}), false
	c.mu.Unlock()
}

// Fired is whether the armed commit ran.
func (c *CommitBetweenReads) Fired() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fired
}

// StatementGate is a pgx tracer that stops at one statement of the connections it traces. Once
// armed, it calls at, once, at the start of the first statement match accepts, with that
// statement's context and connection, before pgx sends the statement, and then returns the context
// as it came: at ends the caller's context there, or waits for the caller to end it. RolledBack
// then delivers how the first ROLLBACK pgx starts on that connection from that statement on ended:
// the statement itself, or the rollback of the transaction it failed.
type StatementGate struct {
	mu          sync.Mutex
	match       func(pgx.TraceQueryStartData) bool
	at          func(context.Context, *pgx.Conn)
	held        *pgx.Conn
	rollingBack bool
	rolledBack  chan error
}

// NewStatementGate is a StatementGate that is not armed yet.
func NewStatementGate() *StatementGate {
	return &StatementGate{rolledBack: make(chan error, 1)}
}

// IsRollback matches the ROLLBACK pgx sends to end a transaction (pgx.Tx.Rollback).
func IsRollback(data pgx.TraceQueryStartData) bool { return data.SQL == "rollback" }

// Arm makes the gate stop at the first statement match accepts from now on.
func (g *StatementGate) Arm(match func(pgx.TraceQueryStartData) bool, at func(context.Context, *pgx.Conn)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.match, g.at = match, at
}

// RolledBack delivers, once, the error the first ROLLBACK pgx starts on the connection the gate
// stopped at, from the statement it stopped at on, ended with: nil where the database rolled it back.
func (g *StatementGate) RolledBack() <-chan error { return g.rolledBack }

func (g *StatementGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.mu.Lock()
	var at func(context.Context, *pgx.Conn)
	if g.at != nil && g.match(data) {
		at, g.at, g.held = g.at, nil, conn
	}
	if conn == g.held && IsRollback(data) {
		g.rollingBack = true
	}
	g.mu.Unlock()
	if at != nil {
		at(ctx, conn)
	}
	return ctx
}

func (g *StatementGate) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	g.mu.Lock()
	ended := conn == g.held && g.rollingBack
	if ended {
		g.held, g.rollingBack = nil, false
	}
	g.mu.Unlock()
	if ended {
		g.rolledBack <- data.Err
	}
}

// RunningStatements is a tracer (Traced, TracedStore) that names the backends of the pool it
// traces that run, at this moment, a statement it matches: from the start pgx reports of that
// statement, sent on its own or in a batch (it is a pgx.BatchTracer too), to the end of that
// statement or that batch. It is how a test names the backend of a call under test that runs on a
// connection the product picks - a transaction it begins on its pool, a statement it sends on
// whichever connection is free, a pool it opens from the pool's configuration, which carries the
// tracer - and whose pid the test cannot read before the call sends it: the statement, while it
// runs, names the call's backend. A backend that ran the statement once and runs another now - an
// earlier attempt's, its connection back in the pool - is named no more, so no pid outlives the
// attempt that sent the statement. A test waits for such a backend to queue behind a lock it
// holds with WaitForRunningQueuedBehind.
type RunningStatements struct {
	matches func(sql string, args []any) bool
	// call is whether r names the statements sent under a context its Within marked
	// (NewRunningCall), whatever their SQL, rather than the ones matches answers true for.
	call    bool
	mu      sync.Mutex
	running map[uint32]int
}

// NewRunningStatements is a RunningStatements on the statements whose SQL holds fragment. It
// panics on an empty fragment: that matches every statement of the pool, so it would name the
// backend of whatever else runs there, the fault a named backend is for.
func NewRunningStatements(fragment string) *RunningStatements {
	if fragment == "" {
		panic("storetest: NewRunningStatements names no statement: give it a fragment of the call's own statement")
	}
	return NewRunningStatementsWhere(func(sql string, _ []any) bool { return strings.Contains(sql, fragment) })
}

// NewRunningStatementsWhere is a RunningStatements on the statements matches answers true for,
// given each one's SQL and arguments: for a statement that other calls on the same pool send too,
// told apart by the arguments the call under test sends it with. It panics on a nil matches.
func NewRunningStatementsWhere(matches func(sql string, args []any) bool) *RunningStatements {
	if matches == nil {
		panic("storetest: NewRunningStatementsWhere names no statement: give it a matcher of the call's own statement")
	}
	return &RunningStatements{matches: matches, running: map[uint32]int{}}
}

// runningOn marks the context of a statement or a batch that r counts as running, with the pid of
// the backend that runs it.
type runningOn struct{ r *RunningStatements }

func (r *RunningStatements) start(ctx context.Context, conn *pgx.Conn) context.Context {
	pid := conn.PgConn().PID()
	r.mu.Lock()
	r.running[pid]++
	r.mu.Unlock()
	return context.WithValue(ctx, runningOn{r}, pid)
}

func (r *RunningStatements) end(ctx context.Context) {
	pid, ok := ctx.Value(runningOn{r}).(uint32)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running[pid]--; r.running[pid] <= 0 {
		delete(r.running, pid)
	}
}

func (r *RunningStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !r.counts(ctx, data.SQL, data.Args) {
		return ctx
	}
	return r.start(ctx, conn)
}

func (r *RunningStatements) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	r.end(ctx)
}

func (r *RunningStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil || !slices.ContainsFunc(data.Batch.QueuedQueries, func(queued *pgx.QueuedQuery) bool {
		return r.counts(ctx, queued.SQL, queued.Arguments)
	}) {
		return ctx
	}
	return r.start(ctx, conn)
}

func (r *RunningStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *RunningStatements) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	r.end(ctx)
}

// Backends is every backend that runs a statement r matches now, in pid order.
func (r *RunningStatements) Backends() []uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.running))
}

// NewRunningCall is a RunningStatements on every statement sent under a context its Within
// marked: the context a test hands the call under test, and that call alone, so a statement
// another call sends on the same pool - a service's own work the test cannot keep off its pool,
// a settlement or a room's appends - is never named for it. pgx hands a tracer the context each
// statement and each batch is sent with, and a context the call derives from the one it was
// handed keeps the mark, so a transaction the call begins, a batch it sends and a statement it
// sends on a pool opened from the traced pool's configuration are each named while they run.
func NewRunningCall() *RunningStatements {
	return &RunningStatements{call: true, running: map[uint32]int{}}
}

// within marks the context of the call a RunningStatements of NewRunningCall names.
type within struct{ r *RunningStatements }

// Within is ctx marked as the context of the call under test that r, a RunningStatements of
// NewRunningCall, names the backends of.
func (r *RunningStatements) Within(ctx context.Context) context.Context {
	return context.WithValue(ctx, within{r}, true)
}

// counts reports whether r names the statement sql, sent with args under ctx.
func (r *RunningStatements) counts(ctx context.Context, sql string, args []any) bool {
	if r.call {
		return ctx.Value(within{r}) != nil
	}
	return r.matches(sql, args)
}
