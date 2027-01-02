package storetest

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func reopenedPool(t testing.TB, pool *store.Pool, configure func(*pgxpool.Config)) (*store.Pool, *pgxpool.Pool) {
	t.Helper()
	if pool.IsRequest() {
		t.Fatal("storetest: open a second system pool and a request pool beside it")
	}
	config := pool.Config()
	configure(config)
	config.ConnConfig.Tracer = tracesCallersStatement(config.ConnConfig.Tracer)
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a second pool on the same database: %v", err)
	}
	reopened := store.NewPool(opened, defaultDecorators...)
	closeThroughTheSharedWait(t, "a second pool on the test's database", reopened)
	return reopened, opened
}

func Reopened(t testing.TB, database *store.Store, configure func(*pgxpool.Config)) *store.Store {
	t.Helper()
	reopened, _ := ReopenedWithPool(t, database, configure)
	return reopened
}

// ReopenedWithPool opens a second pool on database's database, as Reopened does, and also returns
// the pgx pool under it, so a test can Reset every connection of that pool, a connection another
// goroutine holds at that moment included.
func ReopenedWithPool(t testing.TB, database *store.Store, configure func(*pgxpool.Config)) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	reopened, opened := reopenedPool(t, database.Pool, configure)
	second := &store.Store{Pool: reopened}
	second.FileSearch = database.FileSearch
	return withTestDeadline(t, second), opened
}

func SingleConnection(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
	})
}

// RequireSameConnections fails t unless pool's transactions run on the same backends after work as before
// it, and pool opened no connection meanwhile. It begins as many transactions at once as pool may hold
// connections, so work runs beside a full pool that is idle.
func RequireSameConnections(t testing.TB, pool *store.Pool, work func()) {
	t.Helper()
	backends := func() []int {
		t.Helper()
		pids := make([]int, pool.Config().MaxConns)
		for i := range pids {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin on connection %d of the pool: %v", i, err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pids[i]); err != nil {
				t.Fatalf("read the backend of connection %d of the pool: %v", i, err)
			}
		}
		slices.Sort(pids)
		return pids
	}
	before, dialed := backends(), pool.Stat().NewConnsCount()
	work()
	if after, dials := backends(), pool.Stat().NewConnsCount(); !slices.Equal(after, before) || dials != dialed {
		t.Errorf("the pool's transactions run on the backends %v after %d dials, want %v after %d", after, dials, before, dialed)
	}
}

func Traced(t testing.TB, pool *store.Pool, tracer pgx.QueryTracer, params map[string]string) *store.Pool {
	t.Helper()
	traced, _ := reopenedPool(t, pool, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = tracer
		for name, value := range params {
			config.ConnConfig.RuntimeParams[name] = value
		}
	})
	return traced
}

type StatementCounter struct{ count atomic.Int64 }

func (c *StatementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.count.Add(1)
	return ctx
}

func (c *StatementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *StatementCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		c.count.Add(int64(len(data.Batch.QueuedQueries)))
	}
	return ctx
}

func (c *StatementCounter) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *StatementCounter) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (c *StatementCounter) Count() int64 {
	return c.count.Load()
}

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

func (r *StatementRecorder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil {
		return ctx
	}
	queued, _ := store.CallersStatements(data.Batch)
	r.mu.Lock()
	for _, statement := range queued {
		r.sql = append(r.sql, statement.SQL)
	}
	r.mu.Unlock()
	return ctx
}

func (r *StatementRecorder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *StatementRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *StatementRecorder) Statements() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sql...)
}

// StatementArgsRecorder records every statement run on the pool it traces (Traced), with the
// arguments bound to it, where StatementRecorder keeps the SQL alone: a test finds the statements
// the code under test ran by fragments of their SQL (Matching), and explains one with the
// arguments it ran with, so the plan it reads is the one the code got.
type StatementArgsRecorder struct {
	mu         sync.Mutex
	statements []RecordedStatement
}

// RecordedStatement is one statement a StatementArgsRecorder recorded.
type RecordedStatement struct {
	SQL  string
	Args []any
}

func (r *StatementArgsRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, RecordedStatement{SQL: data.SQL, Args: slices.Clone(data.Args)})
	return ctx
}

func (r *StatementArgsRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *StatementArgsRecorder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil {
		return ctx
	}
	queued, _ := store.CallersStatements(data.Batch)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, statement := range queued {
		r.statements = append(r.statements, RecordedStatement{SQL: statement.SQL, Args: slices.Clone(statement.Arguments)})
	}
	return ctx
}

func (r *StatementArgsRecorder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (r *StatementArgsRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// Matching is every statement r has recorded whose SQL holds each of fragments, in the order they
// started.
func (r *StatementArgsRecorder) Matching(fragments ...string) []RecordedStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []RecordedStatement
	for _, statement := range r.statements {
		if !slices.ContainsFunc(fragments, func(fragment string) bool { return !strings.Contains(statement.SQL, fragment) }) {
			found = append(found, statement)
		}
	}
	return found
}

type CommitBetweenReads struct {
	tables   []string
	mu       sync.Mutex
	commit   func()
	inFlight bool
	done     chan struct{}
	fired    bool
}

func NewCommitBetweenReads(tables ...string) *CommitBetweenReads {
	return &CommitBetweenReads{tables: tables}
}

type commitsAtEnd struct{}

func (c *CommitBetweenReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return c.start(ctx, data.SQL)
}

func (c *CommitBetweenReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	c.end(ctx)
}

func (c *CommitBetweenReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, len(data.Batch.QueuedQueries))
	for index, query := range data.Batch.QueuedQueries {
		statements[index] = query.SQL
	}
	return c.start(ctx, statements...)
}

func (c *CommitBetweenReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *CommitBetweenReads) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	c.end(ctx)
}

func (c *CommitBetweenReads) start(ctx context.Context, statements ...string) context.Context {
	if !slices.ContainsFunc(statements, func(sql string) bool {
		return slices.ContainsFunc(c.tables, func(table string) bool { return strings.Contains(sql, table) })
	}) {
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

func (c *CommitBetweenReads) end(ctx context.Context) {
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

func (c *CommitBetweenReads) Arm(commit func()) {
	c.mu.Lock()
	c.commit, c.done, c.fired = commit, make(chan struct{}), false
	c.mu.Unlock()
}

func (c *CommitBetweenReads) Fired() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fired
}

// AfterCommit is a query tracer that runs a step once, right after PostgreSQL answers the first COMMIT
// that stores something after Arm.
type AfterCommit struct{ step atomic.Pointer[func()] }

// Arm sets the step that the next stored COMMIT runs.
func (c *AfterCommit) Arm(step func()) { c.step.Store(&step) }

// TraceQueryStart leaves ctx as it is.
func (c *AfterCommit) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

// TraceQueryEnd runs the step at the end of a COMMIT that stored something.
func (c *AfterCommit) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if !store.AnsweredCommit(data.CommandTag) {
		return
	}
	if step := c.step.Swap(nil); step != nil {
		(*step)()
	}
}

type StatementGate struct {
	mu          sync.Mutex
	match       func(pgx.TraceQueryStartData) bool
	at          func(context.Context, *pgx.Conn)
	held        *pgx.Conn
	rollingBack bool
	rolledBack  chan error
}

func NewStatementGate() *StatementGate {
	return &StatementGate{rolledBack: make(chan error, 1)}
}

func IsRollback(data pgx.TraceQueryStartData) bool { return data.SQL == "rollback" }

func (g *StatementGate) Arm(match func(pgx.TraceQueryStartData) bool, at func(context.Context, *pgx.Conn)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.match, g.at = match, at
}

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
		select {
		case g.rolledBack <- data.Err:
		default:
		}
	}
}

// BatchGate is a StatementGate that also meets a statement sent in a batch, as the writes of an attempt are. Its step
// runs before the batch goes out.
type BatchGate struct{ *StatementGate }

// NewBatchGate is a BatchGate with no step yet (Arm).
func NewBatchGate() BatchGate { return BatchGate{NewStatementGate()} }

// TraceBatchStart meets each statement of the batch in its order.
func (g BatchGate) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		ctx = g.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued.SQL, Args: queued.Arguments})
	}
	return ctx
}

// TraceBatchQuery does nothing.
func (BatchGate) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

// TraceBatchEnd does nothing.
func (BatchGate) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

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
	if !r.matches(data.SQL, data.Args) {
		return ctx
	}
	return r.start(ctx, conn)
}

func (r *RunningStatements) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	r.end(ctx)
}

func (r *RunningStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil || !slices.ContainsFunc(data.Batch.QueuedQueries, func(queued *pgx.QueuedQuery) bool {
		return r.matches(queued.SQL, queued.Arguments)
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
