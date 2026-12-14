package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/clock"
)

// ErrNestedAcquire is the shared pool refusing a second connection to a caller that already
// holds one of its connections.
//
// One caller, one connection, is the rule the pool cannot survive without. A transaction
// holds its connection until it commits; a caller that asks for a second one while it holds a
// row or advisory lock waits for a connection only the callers queued behind that lock can
// release, and they are waiting for the lock. Two anchored writes and two document
// settlements on one issue closed that cycle on a four-connection pool, and nothing but
// pg_terminate_backend recovered it. Rationing connections cannot fix it, and neither can
// SharedPoolSize's size: the queue behind one writer's issue lock is unbounded - a
// settlement per document, every issue-owned event append, the architecture importer - so a
// bigger pool only moves the number of callers it takes.
//
// So work that genuinely needs a connection of its own while a transaction is open takes it
// from a purpose pool of its own (PurposePool) - the rooms pool (docs.RoomsPurpose) for a document
// load, the health pool (processes.HealthPurpose) for the load balancer's probe - not from here.
// Everything else reads through the transaction it is already inside.
//
// This error makes the rule enforce itself. Every entry point that opens one of this pool's
// transactions marks its context (api.Register marks every route; settlement, the architecture
// importer, the outbox publisher, the CLI backfills, the startup seeds and the migrations mark
// their own goroutines), and an acquisition that arrives under a held connection fails here,
// loudly, instead of wedging production.
var ErrNestedAcquire = errors.New(
	"this caller already holds a connection of the pool: a second one would deadlock it",
)

// holding records whether the context's caller holds a connection of this pool: its
// transaction, or one it acquired directly. One writer sets it and one reader tests it, so a
// flag is the whole state - a transaction never opens a second transaction of its own. wrote
// records that a test's statement tracer saw the transaction write (OpenXidWindow), which is what
// gives it its transaction id; the release that clears connection clears it too.
type holding struct {
	connection atomic.Bool
	wrote      atomic.Bool
}

type holdingKey struct{}

// WithTransactionTracking marks ctx so the pool can refuse a second connection while one of its
// transactions is open. API requests are marked by middleware; every background entry point
// that opens a transaction - settlement, the architecture importer, the outbox publisher, the
// CLI backfills, startup seeding and the migrations - marks its own context.
func WithTransactionTracking(ctx context.Context) context.Context {
	if ctx.Value(holdingKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, holdingKey{}, &holding{})
}

// HoldsConnection marks ctx as already holding a pooled connection until the returned release
// runs, so an acquisition under it is refused like one inside a transaction. The durable
// document appends hold their connection directly, outside any transaction of this pool's.
func HoldsConnection(ctx context.Context) (context.Context, func()) {
	ctx = WithTransactionTracking(ctx)
	return ctx, hold(ctx)
}

// hold records that ctx's caller now holds a connection of this pool and returns the release
// that clears it, or nil for a context the pool cannot see, which has no mark to clear. The
// release runs at most once: a holder that releases twice - a transaction that commits and
// then runs its deferred rollback, a cursor drained and then closed - must not clear the mark
// of whatever holds a connection by then.
func hold(ctx context.Context) func() {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok {
		return nil
	}
	state.connection.Store(true)
	return sync.OnceFunc(func() {
		state.connection.Store(false)
		state.wrote.Store(false)
	})
}

func holdsConnection(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.connection.Load()
}

// HoldsPooledConnection reports whether ctx's caller already holds one of this pool's connections:
// its transaction, an open cursor, or a connection it acquired. Work that may be skipped asks
// before it takes one of its own - storing a display tree beside a write (texttrees) is the one
// such caller - because a second connection taken while one is held is the deadlock
// ErrNestedAcquire refuses, and for optional work a quiet skip is better than that refusal, whose
// stack names a call site that is working as intended.
func HoldsPooledConnection(ctx context.Context) bool { return holdsConnection(ctx) }

// InXidWindow reports whether ctx's caller holds one of this pool's connections and its
// transaction is inside its xid window: a test's statement tracer saw a statement of it write
// (OpenXidWindow), so it holds a transaction id from there until it ends. storetest.XidTracer's
// openWindow reads it before it opens a window (store.OpenXidWindow), and a rig that wraps a
// collaborator can read it to refuse a call made inside the window; no rig wraps one today.
// Nothing in production opens a window, so there it is always false, and nothing in production
// reads it.
func InXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.connection.Load() && state.wrote.Load()
}

// OpenXidWindow is the xid window rigs' hook: storetest.XidTracer, a pgx tracer a test installs on
// its pool, calls it with the context of the first statement whose own result says it wrote, inline
// or in a batch, and from then until the transaction ends InXidWindow answers true for that context
// and every context derived from it. It reports whether it marked anything: a context the pool
// cannot see, or one that holds no connection, has nothing to mark. No production code calls it.
func OpenXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok || !state.connection.Load() {
		return false
	}
	state.wrote.Store(true)
	return true
}

// ForConcurrentRead returns a context for one of a caller's reads that run side by side: ctx's
// deadline, cancellation and values, with a hold mark of its own, so that read takes one
// connection and the pool still refuses it a second. Reads sharing one mark would refuse each
// other, since one read's open cursor marks the context they share. A caller already holding a
// connection (its transaction, a cursor, an acquired connection) is refused with
// ErrNestedAcquire, because each of its reads would be a second connection taken while it holds
// one.
func ForConcurrentRead(ctx context.Context) (context.Context, error) {
	if holdsConnection(ctx) {
		logRefusal()
		return nil, ErrNestedAcquire
	}
	return context.WithValue(ctx, holdingKey{}, &holding{}), nil
}

// ReadSideBySide runs reads at once and answers the first error. Each runs on a hold mark of its
// own (ForConcurrentRead), so it takes at most one connection of the pool and one read's open
// cursor refuses no other; a read holds no lock past its own statements and waits on no other
// read, so none waits on another: a read opens no transaction, or one of its own that only reads
// and commits once its statements end (the board's reads of its stored facts,
// legionfacts.ReadOpen and ReadShownClosed), or reads in one that only reads, which its caller
// opened before the group on a hold mark of its own and the read commits once its statements end
// (legion/metrics' read opens it, and readSampled reads in it and commits it). A caller that holds
// a connection is refused (ErrNestedAcquire) before any read starts.
func ReadSideBySide(ctx context.Context, reads ...func(ctx context.Context) error) error {
	group, groupCtx := errgroup.WithContext(ctx)
	for _, read := range reads {
		readCtx, err := ForConcurrentRead(groupCtx)
		if err != nil {
			_ = group.Wait()
			return err
		}
		group.Go(func() error { return read(readCtx) })
	}
	return group.Wait()
}

// ForConcurrentWorker returns a context for one of a caller's goroutines that run side by side
// for as long as the caller lives: ctx's deadline, cancellation and values, with a hold mark of
// its own, always a fresh one. A worker that takes a connection - a transaction, a cursor - marks
// only itself, so its siblings are still free to take theirs, and the pool still refuses each
// worker a second connection of its own.
//
// It differs from the other two marks by never reusing ctx's: WithTransactionTracking hands back
// the mark ctx already carries, which siblings sharing it would set and clear under each other,
// and ForConcurrentRead refuses a caller that holds a connection. A worker's mark is its own
// whatever the parent carries, so the caller must start these goroutines outside any transaction
// or connection of this pool's: a process-lifetime context, as room sync's lanes run off
// (docs.Service.RegisterRoomSync), or a request's once its write has committed, as a broadcast's
// detached delivery runs on (api.server.deliverBroadcast). A fresh mark cannot see a connection
// the parent holds.
func ForConcurrentWorker(ctx context.Context) context.Context {
	return context.WithValue(ctx, holdingKey{}, &holding{})
}

// loggedSites remembers the call sites that have already logged a refusal, so a caller that
// trips the guard in a loop reports its stack once instead of flooding the log. The error
// itself is returned to every caller, every time.
var loggedSites sync.Map

func logRefusal() {
	var caller [1]uintptr
	// Skip runtime.Callers, logRefusal, guard, and the pool method that called it.
	if runtime.Callers(4, caller[:]) == 0 {
		return
	}
	if _, seen := loggedSites.LoadOrStore(caller[0], struct{}{}); seen {
		return
	}
	slog.Error("dispatch: second pooled connection requested while one is held",
		"error", ErrNestedAcquire, "stack", string(debug.Stack()))
}

// Pool is the shared Dispatch connection pool. Every way it hands out a connection refuses one
// asked for while the caller already holds one; see ErrNestedAcquire. The pgx pool is private
// so no caller can reach past the refusal.
//
// Pool sends each statement, and hands out each connection of the shared pool, through its Conn:
// the pgx pool's own, under each decorator the pool was opened with (WithDecorator). With no
// decorator, each statement goes as the caller wrote it. A decorator may bind a statement, send it
// otherwise or refuse it: the past-time reads' decorator (asof.WithCutDecorator) binds each
// statement under a context that carries a cut to that cut, and refuses each connection that the
// pool hands out under it, the ones Hijack and Dedicated dial beside it among them
// (contextChecker). Each exported method runs the nested-acquire guard before it calls its Conn, so
// a held connection is refused as ErrNestedAcquire whatever a decorator would do, and the refusal
// names the method's caller (logRefusal).
//
// Pool names no feature. It holds no purpose pool, and no method of it opens, returns or reports
// one: each purpose pool is declared by the package that uses it (Purpose) and opened beside this
// pool through a PurposePool, which its user owns and closes. A statement sent through a purpose
// pool goes through none of this pool's decorators, unless its user serves it under them
// (WithSameDecorators).
type Pool struct {
	// conn is the shared pgx pool's Conn under the pool's decorators, in the order they were
	// given (NewPool). decorators is that list, and checkers each layer of conn that checks a
	// context before a dial beside the pool (contextChecker).
	conn       Conn
	decorators []Decorator
	checkers   []contextChecker
}

// Conn is what a Pool sends its statements through and takes the shared pool's connections from:
// the methods of *pgxpool.Pool that the Pool's own methods call, and BeginRead. A Pool's Conn is
// the pgx pool's own (baseConn) under each of the pool's decorators, so a decorator sees each
// statement that the Pool sends and each connection that it hands out, after the nested-acquire
// guard has let the call through. The pgx pool's own Conn tracks each transaction that Begin and
// BeginTx open, as the Pool's transactions are tracked: it marks the caller as holding a connection
// until the transaction ends, and takes the BeforeCommit step of the caller's context (trackedTx).
type Conn interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
	Begin(ctx context.Context) (pgx.Tx, error)
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
	// BeginRead opens a read-only transaction that marks no hold and takes no BeforeCommit step,
	// for a statement the caller sent outside any transaction that a decorator sends in a
	// transaction of its own and ends itself: the transaction is no caller's, so it leaves the
	// caller's mark and step as the statement sent alone leaves them, and Postgres refuses every
	// write in it, so no write commits outside the caller's own transactions through it. No method
	// of Pool calls it, and a decorator returns rows, a row or a batch's results of it, never the
	// transaction.
	BeginRead(ctx context.Context) (pgx.Tx, error)
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
	AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error
	AcquireAllIdle(ctx context.Context) []*pgxpool.Conn
	CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error)
	Config() *pgxpool.Config
	Stat() *pgxpool.Stat
	Close()
}

// Decorator wraps a Conn: each call a Pool makes of its Conn reaches the decorator, which passes it
// on to the Conn it wraps, changes it or refuses it.
type Decorator func(Conn) Conn

// PoolOption is a choice that Open and NewPool make of the Pool they return.
type PoolOption func(*poolOptions)

type poolOptions struct {
	decorators         []Decorator
	budget             Budget
	maxConnIdleTime    time.Duration
	hasMaxConnIdleTime bool
}

// WithDecorator wraps the Pool's Conn in decorate. Each decorator wraps the Conn the ones given
// before it made, so the last one given sees each call first.
func WithDecorator(decorate Decorator) PoolOption {
	return func(options *poolOptions) {
		options.decorators = append(options.decorators, decorate)
	}
}

// WithSameDecorators wraps the Pool's Conn in base's decorators, in base's order (Decorators): a
// pool opened beside base on its database, of a shape of its own, serves through what base serves
// through.
func WithSameDecorators(base *Pool) PoolOption {
	return func(options *poolOptions) {
		options.decorators = append(options.decorators, base.decorators...)
	}
}

// contextChecker is a layer of a Pool's Conn that refuses method under ctx, or answers nil, for a
// connection dialled beside the Pool's Conn (checkContext). A decorator that refuses a connection
// it hands out under a context refuses these the same way.
type contextChecker interface {
	CheckContext(ctx context.Context, method string) error
}

// NewPool wraps an open pgx pool, under the decorators that opts give (WithDecorator). The pool's
// opener chose its size and its idle time, so NewPool reads no other option (WithBudget,
// WithMaxConnIdleTime).
func NewPool(pool *pgxpool.Pool, opts ...PoolOption) *Pool {
	var options poolOptions
	for _, option := range opts {
		option(&options)
	}
	p := &Pool{conn: baseConn{Pool: pool}, decorators: options.decorators}
	for _, decorate := range options.decorators {
		p.conn = decorate(p.conn)
		if checker, ok := p.conn.(contextChecker); ok {
			p.checkers = append(p.checkers, checker)
		}
	}
	return p
}

// Decorators is the decorators the pool was opened with, in the order they were given.
func (p *Pool) Decorators() []Decorator { return slices.Clone(p.decorators) }

// checkContext asks each layer of the pool's Conn that checks a context (contextChecker) whether
// method may dial a connection under ctx, and answers the first refusal. Hijack and Dedicated ask
// it of the shared pool before they dial: the connection they hand out sends what its caller
// writes, through no decorator. It is not the nested-acquire guard, which a connection of their
// own is outside.
func (p *Pool) checkContext(ctx context.Context, method string) error {
	for _, checker := range p.checkers {
		if err := checker.CheckContext(ctx, method); err != nil {
			return err
		}
	}
	return nil
}

// baseConn is a pgx pool's own Conn, the one a Pool's decorators wrap. Its Begin and BeginTx track
// the transaction they open; its BeginRead opens a read-only one that nothing tracks.
type baseConn struct {
	*pgxpool.Pool
}

// Begin is BeginTx with no options.
func (c baseConn) Begin(ctx context.Context) (pgx.Tx, error) {
	return c.BeginTx(ctx, pgx.TxOptions{})
}

// BeginTx opens a transaction with options and tracks it (trackedTx). A transaction with nothing to
// do at either end - no hold mark to clear and no BeforeCommit step to take - is handed on as pgx
// opened it: a trackedTx around it would only forward its Commit and Rollback. A decorator that
// wraps the transaction wraps it outside the tracking, so the step is given the transaction pgx
// opened.
func (c baseConn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	release := hold(ctx)
	beforeCommit, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	if release == nil && beforeCommit == nil {
		return tx, nil
	}
	return &trackedTx{Tx: tx, release: release, beforeCommit: beforeCommit}, nil
}

// BeginRead opens a read-only transaction, as pgx opens it: it marks no hold and takes no
// BeforeCommit step.
func (c baseConn) BeginRead(ctx context.Context) (pgx.Tx, error) {
	return c.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
}

// SharedPoolSize bounds the shared pool, deliberately and in code. pgx's default,
// max(4, NumCPU), is four on production's one Fargate task at cpu="512", and a connection per
// blocked writer is all it takes to starve everything else: with four writers parked on one
// issue's row lock, a read of an unrelated issue waited the whole seventeen seconds the lock
// was held, where sixteen connections served 3,853 such reads at a four-millisecond median.
// The ceiling is picked here rather than derived from the task's CPU allotment or read out of
// the DSN another repository's URL builder writes. It is 64, from 16, since 2026-10-27: a
// request takes a connection per statement one after another (an issue read once took six
// statements, two more when the issue had documents, two more when it had open asks, and one per
// artifact; it now takes two batches),
// so under ~240 agent requests a minute the API held all sixteen and every other request waited
// seconds for one. The database bounds it from above. Dispatch's database is the gcp:Dispatch
// component's Cloud SQL Postgres instance, whose default max_connections follows its tier's
// memory (https://cloud.google.com/sql/docs/postgres/flags, max_connections), and every server
// pod opens up to testlimits.ConnectionsPerProcess. During a roll, every pod that holds
// connections (the replicas, the surge pod and pods still terminating, for up to their grace
// period) times that sum must fit in max_connections less PostgreSQL's 3 superuser-reserved
// slots, so raising a pool or the pod count is checked against it: read SHOW max_connections on
// the instance before raising either. A new purpose pool, or a new permanent caller of the
// listener pool (Hijack, Dedicated), goes into testlimits.ConnectionsPerProcess with it.
const SharedPoolSize = 64

// healthProbeTimeout bounds the health probe's own wait, dial and query together, and owns the
// argument for why the probe is bounded at all. Every prober treats silence as a dead process:
// the ALB fails a poll at five seconds and three consecutive failures replace the task,
// cancelling every in-flight request of every other client, and the compose healthcheck and
// the deploy script are tighter still at three (deploy/compose/dispatch.compose.yml,
// deploy/scripts/autodeploy.sh). Two seconds fits inside the tightest of them, so a database
// that has stopped answering comes back as a 503 they can read.
//
// Nothing else bounds it usefully. A cold dial is floored at two minutes, not unbounded -
// pgxpool sets ConnectTimeout to two minutes whenever the config leaves it at zero, under
// pgx's own "ensure that a connect won't hang forever", and pgconn applies that to the whole
// connection process - but two minutes is forty times the tightest deadline above. Once the
// connection is up nothing bounds the query at all, because an http.Server request context
// carries no deadline, and warm is production's normal state: the probe runs every few seconds
// and an idle connection lives for half an hour. A link that drops packets - a security-group
// change, an availability-zone partition, an endpoint that accepts and then stalls - is the
// unbounded case whenever the connection was already open.
const healthProbeTimeout = 2 * time.Second

// HealthProbeTimeout is healthProbeTimeout, for cmd/dispatch: its shutdown's health probes each
// run within it (shutdownProbes), its boot refuses a test process's
// DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT longer than it, and a row of its tests
// (TestAHealthProbeOverAnOpenConnectionToAFrozenDatabaseEndsAtTheStoresBound) holds that it ends a
// probe over an open connection, the warm case above.
const HealthProbeTimeout = healthProbeTimeout

// ErrPoolClosed is a connection asked for after the pool was released.
var ErrPoolClosed = errors.New("connection pool is closed")

// Purpose declares a purpose pool: a pool of its own beside the shared pool, for work that must
// not wait for the shared pool's connections, or must not hold one of them for long. The package
// that uses the pool declares it, with its size and the argument for that size (docs.RoomsPurpose,
// processes.HealthPurpose, events.HorizonPurpose and the others), and opens it through a
// PurposePool, the one way store opens one.
type Purpose struct {
	// Name names the pool in the error of an open that failed, and in a Budget.
	Name string
	// Size is the most connections the pool opens (pgxpool's MaxConns) at production's size, which
	// every deployment runs; a test process's connection budget can open it smaller (Budget.Of).
	Size int32
	// MinSize is the fewest connections at which the pool still serves each of its callers without
	// a deadlock: the floor a test process's connection budget scales it to, and never below
	// (NewBudget). Its user argues it beside Size. A pool no budget scales leaves it zero.
	MinSize int32
	// ApplicationName is how the pool's connections name themselves in pg_stat_activity, so a
	// reader of the database's sessions can tell the pool's work from a request; empty keeps the
	// shared pool's name.
	ApplicationName string
}

// PurposePool is a purpose pool (Purpose) beside a shared pool, on its database: opened on demand,
// at its first Open, from a copy of the shared pool's configuration, and closed by its owner, the
// caller that made it. The copy keeps the shared pool's tracer and its AfterConnect, so the pool's
// connections give back a large statement's arguments on release (argumentReleaser) and carry
// sessionSettings, as the shared pool's do, and keeps any MaxConnIdleTime and HealthCheckPeriod
// configured on the shared pool (WithMaxConnIdleTime). A purpose pool is outside the shared pool's
// nested-acquire guard (ErrNestedAcquire): a connection that belongs to no shared-pool caller
// cannot close the cycle the guard prevents. A statement sent on it goes through none of the
// shared pool's decorators; a user that serves under them wraps the opened pool in NewPool with
// WithSameDecorators.
type PurposePool struct {
	base *Pool
	spec Purpose
	// mu guards the open against the close: one lock, so an Open that loses the race to Close
	// is told the pool is closed rather than opening one nothing will ever close.
	mu     sync.Mutex
	pool   *pgxpool.Pool
	closed bool
}

// NewPurposePool declares spec's pool beside base. It opens nothing: the pool opens at its first
// Open.
func NewPurposePool(base *Pool, spec Purpose) *PurposePool {
	return &PurposePool{base: base, spec: spec}
}

// Open is the pool, opened at the first call: sized at the Purpose's Size, copied from the shared
// pool's configuration, and named its ApplicationName in pg_stat_activity where it gives one.
// Every call answers the same pool, and every call from the moment Close begins answers
// ErrPoolClosed.
func (p *PurposePool) Open() (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if p.pool != nil {
		return p.pool, nil
	}
	// Config answers a copy (pgxpool.Pool.Config), so the settings below change no other pool's.
	config := p.base.Config()
	config.MaxConns = p.spec.Size
	// Both minimums, not just MinConns: a floor inherited from the shared pool's DSN would be
	// a target these pools cannot reach - pool_min_idle_conns=2 on a one-connection health
	// pool - which pgxpool re-attempts, and puddle refuses as full, every health-check period.
	config.MinConns = 0
	config.MinIdleConns = 0
	if p.spec.ApplicationName != "" {
		if config.ConnConfig.RuntimeParams == nil {
			config.ConnConfig.RuntimeParams = make(map[string]string)
		}
		config.ConnConfig.RuntimeParams["application_name"] = p.spec.ApplicationName
	}
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open %s pool: %w", p.spec.Name, err)
	}
	p.pool = opened
	return opened, nil
}

// Stat is the pool's Stat, or nil while it has not been opened: reading it opens nothing, so a
// reader of the pool's figures costs no connection. A pool that is closing still answers, so a
// count of the connections in use (ConnectionUseOf) counts those its close waits for.
func (p *PurposePool) Stat() *pgxpool.Stat {
	p.mu.Lock()
	pool := p.pool
	p.mu.Unlock()
	if pool == nil {
		return nil
	}
	return pool.Stat()
}

// Close closes the pool and returns once every connection in use has come back; Open refuses from
// the moment it begins (ErrPoolClosed). A pool never opened has nothing to close, and a second
// Close does nothing.
func (p *PurposePool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	pool := p.pool
	p.mu.Unlock()
	if pool != nil {
		pool.Close()
	}
}

// SharedPurpose is the shared pool in the terms a test process's connection budget scales pools
// in (NewBudget): SharedPoolSize connections, never fewer than two. A caller that holds a
// connection asks for no second one on the same context (ErrNestedAcquire), except the decisions
// step, which holds one for its session lock while its pass's statements and transactions take
// another, one at a time (docs.DecisionStep, acquireStepConn), and the search index build, whose
// lock watch reads on a second while its builds run on the first. The watch runs independently
// while a build's statement runs, and a holder's diagnosis after a timed-out wait acquires the
// second only within a bound (searchIndexWatchConn), so two connections serve every caller. Open
// opens the shared pool at the size a budget gives it (WithBudget); no PurposePool opens it.
var SharedPurpose = Purpose{Name: "shared", Size: SharedPoolSize, MinSize: 2}

// Budget is the size each pool of a test process opens at under that process's connection budget
// (NewBudget), by the Name of the pool's Purpose: what a process that DISPATCH_TEST_POOL_BUDGET
// gives a budget opens its pools at, so that the Dispatch processes a test suite starts fit a test
// server too small for production's sizes. The zero Budget is no budget, which every deployment
// runs: each pool opens at its Purpose's Size.
type Budget struct {
	sizes map[string]int32
}

// Of is spec at the size b gives its pool, or as declared where b gives a pool of its name none.
func (b Budget) Of(spec Purpose) Purpose {
	if size, ok := b.sizes[spec.Name]; ok {
		spec.Size = size
	}
	return spec
}

// MinBudget is the fewest connections NewBudget spreads over pools: every pool at its MinSize,
// beside the fixed connections no budget scales.
func MinBudget(fixed int, pools ...Purpose) int {
	least := fixed
	for _, pool := range pools {
		least += int(pool.MinSize)
	}
	return least
}

// NewBudget is the Budget of a test process that may open budget connections to Postgres in all:
// fixed of them are what it opens outside pools whatever its budget, and pools, each of a Name of
// its own, are the pools the budget scales, declared at production's sizes. Every pool starts at
// its MinSize; what the budget leaves beyond the minimums and fixed is shared among the pools in
// proportion to what each gives up from its production size, rounded down, and the connections the
// rounding leaves go one each to the pools it took most from, so the sizes use the whole budget. A
// budget that holds production's sizes gets exactly them. A budget below MinBudget is refused.
func NewBudget(budget, fixed int, pools ...Purpose) (Budget, error) {
	least := MinBudget(fixed, pools...)
	if budget < least {
		return Budget{}, fmt.Errorf("a budget of %d connections is below the %d one Dispatch process opens with every pool at its smallest (store.MinBudget)",
			budget, least)
	}
	sizes := make(map[string]int32, len(pools))
	givenUp := 0
	for _, pool := range pools {
		sizes[pool.Name] = pool.Size
		givenUp += int(pool.Size - pool.MinSize)
	}
	spare := budget - least
	if spare >= givenUp {
		return Budget{sizes: sizes}, nil
	}
	handed := 0
	remainders := make([]int, len(pools))
	for i, pool := range pools {
		share := spare * int(pool.Size-pool.MinSize)
		sizes[pool.Name] = pool.MinSize + int32(share/givenUp)
		handed += share / givenUp
		remainders[i] = share % givenUp
	}
	// The order the pools are given in breaks a tie, so one budget always gives the same sizes.
	order := make([]int, len(pools))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return remainders[b] - remainders[a] })
	for _, i := range order[:spare-handed] {
		sizes[pools[i].Name]++
	}
	return Budget{sizes: sizes}, nil
}

// Healthy reports the highest schema migration Postgres has applied, read within
// healthProbeTimeout on a connection of health, a pool nothing else uses (processes.HealthPurpose);
// the read is the reachability probe too, so an error means the database did not answer. /healthz
// makes this read through HealthyOnBy on clock.Real, under the end its handler is given (the zero
// value, healthProbeTimeout, in a deployment), and it must never queue behind a writer: proving the
// shared pool has a free connection is the wrong question, because during a busy period it
// legitimately has none. Like every purpose pool the health pool is outside the nested-acquire
// guard, because a separate pool cannot close the cycle the guard prevents.
//
// The version is read from schema_migrations on every call rather than remembered from this
// process's own Migrate, so it reports what the database holds: a deploy check compares it with
// the highest migration in the commit the image was built from.
//
// It answers for as long as health is open, so a caller that closes health after the shared pool
// (cmd/dispatch's shutdown) can tell, while the shared pool's close waits for the connections
// still in use, a database still finishing work from one that has stopped answering; once health
// is closed it refuses (ErrPoolClosed).
func Healthy(ctx context.Context, health *PurposePool) (int, error) {
	return HealthyOn(ctx, health, clock.Real())
}

// HealthyOn is Healthy with healthProbeTimeout armed on c, for a caller whose own waits run on a
// clock a test moves, such as a shutdown that counts failed probes toward its decision to exit
// and whose test ends each probe by moving a clocktest.Fake to the bound. The bound is the read's,
// armed on c alone with no wall-clock bound beneath it, so a read on a fake ends when the test
// moves the fake there and never because the test was slow to: on a fake, the read's context
// reports no deadline of its own (TestHealthyOnEndsItsProbeAtTheBoundArmedOnItsClock). It is not a
// cold dial's: pgxpool's two-minute ConnectTimeout bounds a dial on the wall clock
// (healthProbeTimeout). Healthy is HealthyOn on clock.Real, and a nil c is clock.Real.
func HealthyOn(ctx context.Context, health *PurposePool, c clock.Clock) (int, error) {
	return HealthyOnBy(ctx, health, c, clock.Deadline{})
}

// HealthyOnBy is HealthyOn with its bound the end a test gave it (d, a clock.Deadline) in
// healthProbeTimeout's place, armed on c as d.WithTimeout arms it: the zero value keeps
// healthProbeTimeout, a moment bounds the read there on c, and no end arms nothing, so only the
// caller's context bounds the read. A deployment passes the zero value.
func HealthyOnBy(ctx context.Context, health *PurposePool, c clock.Clock, d clock.Deadline) (int, error) {
	if c == nil {
		c = clock.Real()
	}
	pool, err := health.Open()
	if err != nil {
		return 0, err
	}
	// Derived from the caller's context, as ReadSchemaVersion's bound is.
	ctx, cancel := d.WithTimeout(c, ctx, healthProbeTimeout)
	defer cancel()
	return readSchemaVersion(ctx, pool)
}

// ReadSchemaVersion is Healthy with a bound the caller names, for the one caller whose read is not
// the serving process's: it reads the highest schema migration Postgres has applied, within
// bound, on a connection of health, and an error means the database did not answer.
// healthProbeTimeout is argued for a warm process - /healthz runs every few seconds on a
// connection the health pool already holds open - and it must stay tight, because the probers that
// read a slow answer as a dead process are tighter still. The boot's one probe
// (cmd/dispatch/registry.go) is the opposite case: the health pool opens on its first read
// (PurposePool.Open), so that read always pays a fresh dial, and two seconds bounds the query where
// it has to bound the dial as well. A caller that is always cold names a bound that covers one.
func ReadSchemaVersion(ctx context.Context, health *PurposePool, bound time.Duration) (int, error) {
	pool, err := health.Open()
	if err != nil {
		return 0, err
	}
	// Derived from the caller's context, so a request the client already gave up on ends with
	// it instead of holding the probe's one connection for the full bound.
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return readSchemaVersion(ctx, pool)
}

// readSchemaVersion is the health probe's read on health, under the bound ctx carries: the highest
// schema migration Postgres has applied.
func readSchemaVersion(ctx context.Context, health *pgxpool.Pool) (int, error) {
	// The cast holds the result at bigint whichever type the column has: a connection that
	// prepared this read while schema_migrations.version was an integer would otherwise fail it
	// once after a boot widens the column ("cached plan must not change result type").
	var version int
	if err := health.QueryRow(ctx, "select coalesce(max(version), 0)::bigint from schema_migrations").Scan(&version); err != nil {
		return 0, err
	}
	return version, nil
}

// Hijack returns one connection of its own for LISTEN, from dial, the process's listener pool
// (pglisten.DialPoolSize), hijacked as soon as it is opened, so it holds no connection of shared
// or of dial. The caller closes it. The events outbox (outbox/lease.go) holds one for the life of
// the process, as does the test hooks' fan-out (api/test_hooks_fanout.go) under
// DISPATCH_TEST_HOOKS; the delivery hub (api/delivery_live_hub.go) and the event stream relay
// (api/event_stream_relay.go) each hold one while something subscribes to them, and close it when
// the last subscriber leaves. A connection of the shared pool held that long would be one fewer
// for every request, and a LISTEN on a pooled connection would end when the pool recycled it. A
// decorator of shared that refuses the connections it hands out under ctx refuses this one too,
// before it is dialled (checkContext).
func Hijack(ctx context.Context, shared *Pool, dial *PurposePool) (*pgx.Conn, error) {
	if err := shared.checkContext(ctx, "Listener"); err != nil {
		return nil, err
	}
	return hijack(ctx, dial)
}

// Dedicated returns one connection of its own, as Hijack does, that pg_stat_activity names
// applicationName. The caller closes it. It is outside the nested-acquire guard
// (ErrNestedAcquire) for the reason the purpose pools are: a connection that belongs to no
// shared-pool caller cannot close the cycle the guard prevents, so a request holding one of the
// shared pool's transactions may use one. Two such connections are held per process: the shared
// listener hub that cmd/dispatch dials, whose name is how every Dispatch process reads which
// processes are listening (docs.ListenerApplicationPrefix), and the document rooms' NOTIFY sender
// (docs/room_sync.go), which a request inside a transaction sends through. A decorator of shared
// refuses it before it is dialled, as it refuses Hijack's (checkContext).
func Dedicated(ctx context.Context, shared *Pool, dial *PurposePool, applicationName string) (*pgx.Conn, error) {
	if err := shared.checkContext(ctx, "Dedicated"); err != nil {
		return nil, err
	}
	conn, err := hijack(ctx, dial)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `select set_config('application_name', $1, false)`, applicationName); err != nil {
		// Bounded, so a connection that went half-open between its dial and this statement
		// cannot hold the caller in its Terminate.
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
		return nil, fmt.Errorf("name the connection %s: %w", applicationName, err)
	}
	return conn, nil
}

// hijack takes a connection of dial and hijacks it, so it leaves with its caller and dial holds
// none between dials.
func hijack(ctx context.Context, dial *PurposePool) (*pgx.Conn, error) {
	listen, err := dial.Open()
	if err != nil {
		return nil, err
	}
	conn, err := listen.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return conn.Hijack(), nil
}

// LeaseCallers is a lease pool handed out as reservations, one per caller that can be inside a
// lease or a hold statement at the same moment (duty.LeasePoolSize says why that is the rule). The
// pool itself is not handed out: a caller reaches a connection only through the reservation it
// takes by name (For), which is what ties the pool's size to the callers the process really
// wires.
//
// What it counts is the reservations taken, not the goroutines that use them: For hands every
// name the same pool, so a caller that reserves once and then runs a second goroutine on the
// reservation, and a reservation passed to a second consumer, are both outside what Complete can
// see.
type LeaseCallers struct {
	pool LeasePool
	// purpose is the lease pool's declaration, which Close closes.
	purpose *PurposePool
	// size is how many connections the callers reserve: the count Complete holds the reservations
	// to.
	size int
	// mu guards the reserved names and the exit: the server takes the names one at a time from the
	// goroutine that wires it, and a caller reserving from a goroutine of its own must not be lost
	// from the count.
	mu       sync.Mutex
	reserved []string
	// exit is serving shutdown's exit deadline (ArmExit), which bounds Close's wait for a cancelled
	// lease callback; zero is none.
	exit time.Time
}

// NewLeaseCallers opens pool, a lease pool whose callers reserve size connections, and returns the
// registry of its callers, which closes pool (Close). Every caller that reserves through one
// registry is counted in the same place, so a process makes one for its lease pool and hands it to
// every caller it wires.
func NewLeaseCallers(pool *PurposePool, size int) (*LeaseCallers, error) {
	opened, err := pool.Open()
	if err != nil {
		return nil, err
	}
	return &LeaseCallers{pool: LeasePool{pool: opened}, purpose: pool, size: size}, nil
}

// For reserves a connection of the lease pool for name and returns the pool it comes from: the
// duty.Leases a lease is taken on and the duty.Holds a hold's statements run on. Each caller that
// can hold a connection while another does reserves its own name - one intake's hold is two
// callers, its renewal goroutine and the intake's own - and a name reserved already is refused,
// since two callers cannot share one connection. The pool tracks callbacks run under
// duty.Exclusive so serving shutdown can stop waiting for them (Close).
func (c *LeaseCallers) For(name string) (*LeasePool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.Contains(c.reserved, name) {
		return nil, fmt.Errorf("%q has reserved a connection of the lease pool already: each caller that can hold one while another does reserves a name of its own", name)
	}
	c.reserved = append(c.reserved, name)
	return &c.pool, nil
}

// ForAll reserves a connection of the lease pool for each caller of names, in order (For), and
// returns the pool they take them from: a group of callers that work together, such as a hold's
// holder and its renewal goroutine, reserves them here at once. The error of a name For refuses
// names that caller, and the names before it stay reserved. No name at all is refused too, since
// a caller reaches the pool only through a reservation.
//
// These callers use the underlying pool directly: shutdown joins the intakes and keyword fill
// before closing the pool, and hold statements are not leased callbacks.
func (c *LeaseCallers) ForAll(names ...string) (*pgxpool.Pool, error) {
	if len(names) == 0 {
		return nil, errors.New("reserve the lease pool: no caller named")
	}
	for _, name := range names {
		if _, err := c.For(name); err != nil {
			return nil, fmt.Errorf("reserve the lease pool for %s: %w", name, err)
		}
	}
	return c.pool.pool, nil
}

// Reserved is the names that have reserved a connection, in the order they took it.
func (c *LeaseCallers) Reserved() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reserved)
}

// Complete answers whether the callers reserved are exactly the connections the lease pool has,
// and names them when they are not. The server calls it once every reservation is taken and
// before it starts any loop, and refuses to serve on its error: a caller short of a connection
// waits for one for as long as the longest pass, which is minutes for the compaction, and a
// connection short of a caller is one the process counts (testlimits.ConnectionsPerProcess) and
// nothing uses: the pool sets no minimum and dials only on an acquire, so that connection is never
// opened. It holds the callers to size, production's (duty.LeasePoolSize), in a test process whose
// connection budget opened the pool smaller (Budget) too: what it checks is the wiring a deployment
// runs, and that process's callers take turns at the connections its budget left them.
func (c *LeaseCallers) Complete() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reserved) == c.size {
		return nil
	}
	return fmt.Errorf("%d callers reserved a connection of the lease pool and it has %d: it holds one connection per caller that can be inside a lease or a hold statement at the same moment, so a caller added here is a connection added to the size the pool is declared with (duty.LeasePoolSize); reserved: %s",
		len(c.reserved), c.size, strings.Join(c.reserved, ", "))
}

// ArmExit gives serving shutdown's exit deadline to Close. It bounds only Close's wait for
// cancelled callbacks still running under duty.Exclusive, not its wait for database statements.
func (c *LeaseCallers) ArmExit(deadline time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.exit = deadline
}

// Close closes the lease pool (NewLeaseCallers) and returns once every connection of it in use has
// come back, except for cancelled lease callbacks still running at the exit deadline ArmExit
// armed: at that moment it detaches their sessions (LeasePool), so the close stops waiting for
// them. A reservation's Acquire after it fails, as the pool is closed.
func (c *LeaseCallers) Close() {
	c.mu.Lock()
	exit := c.exit
	c.mu.Unlock()
	if !exit.IsZero() {
		timer := time.AfterFunc(time.Until(exit), c.pool.detachStoppedPasses)
		defer timer.Stop()
	}
	c.purpose.Close()
}

// LeasePool is the pool handed to a named lease caller. SQL runs on an acquired connection;
// duty.Exclusive registers that connection while running its pass.
type LeasePool struct {
	pool *pgxpool.Pool

	mu         sync.Mutex
	exitPassed bool
	active     map[*pgxpool.Conn]leasePass
}

type leasePass struct {
	ctx      context.Context
	detached *pgx.Conn
}

func (p *LeasePool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	return p.pool.Acquire(ctx)
}

func (p *LeasePool) Stat() *pgxpool.Stat { return p.pool.Stat() }

// StartLeasePass registers the session only for the callback, which does not use conn.
// A cancelled callback that has not started by the exit deadline must not start one now.
func (p *LeasePool) StartLeasePass(ctx context.Context, conn *pgxpool.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exitPassed && ctx.Err() != nil {
		return false
	}
	if p.active == nil {
		p.active = make(map[*pgxpool.Conn]leasePass)
	}
	p.active[conn] = leasePass{ctx: ctx}
	return true
}

// FinishLeasePass stops tracking conn before the caller can touch it again. A non-nil return
// hands the caller the detached session to close instead of recording or unlocking through conn.
func (p *LeasePool) FinishLeasePass(conn *pgxpool.Conn) *pgx.Conn {
	p.mu.Lock()
	defer p.mu.Unlock()
	pass := p.active[conn]
	delete(p.active, conn)
	return pass.detached
}

func (p *LeasePool) detachStoppedPasses() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exitPassed = true
	for conn, pass := range p.active {
		if pass.ctx.Err() == nil {
			continue
		}
		// Hijack removes the session from pgxpool's close wait without using the socket or
		// unlocking. Only the callback's return (or process exit) may end the session.
		pass.detached = conn.Hijack()
		p.active[conn] = pass
	}
}

// Close closes the shared pool and returns once every connection in use has come back. It closes
// no purpose pool: each is closed by its owner, the caller that made it (PurposePool.Close).
func (p *Pool) Close() { p.conn.Close() }

// Config returns a copy of the pool's configuration.
func (p *Pool) Config() *pgxpool.Config { return p.conn.Config() }

// Stat reports the pool's current connection counts.
func (p *Pool) Stat() *pgxpool.Stat { return p.conn.Stat() }

// ConnectionUse is how many connections of some pools are in use, and how many those pools have
// taken back since they opened, whether returned or discarded (ConnectionUseOf).
type ConnectionUse struct {
	InUse    int32
	Returned int64
}

// ConnectionUseOf is the ConnectionUse of shared and of each pool of extras, read from their Stat:
// a purpose pool not opened yet counts nothing, and reading it opens nothing. The caller names the
// pools it counts; the health probe's pool is never among them, since it is how a caller asks
// whether the database answers.
func ConnectionUseOf(shared *Pool, extras ...*PurposePool) ConnectionUse {
	var use ConnectionUse
	count := func(stat *pgxpool.Stat) {
		use.InUse += stat.AcquiredConns()
		use.Returned += stat.AcquireCount() - int64(stat.AcquiredConns())
	}
	count(shared.Stat())
	for _, extra := range extras {
		if stat := extra.Stat(); stat != nil {
			count(stat)
		}
	}
	return use
}

// guard refuses ctx a connection while its caller holds one (ErrNestedAcquire). Each exported
// method that hands out one of this pool's connections runs it first, itself, before it calls its
// Conn: so a refusal records the caller that asked rather than one of this pool's own frames or a
// decorator's (logRefusal skips guard and that method), and no decorator sees a call it refuses.
func (p *Pool) guard(ctx context.Context) error {
	if !holdsConnection(ctx) {
		return nil
	}
	logRefusal()
	return ErrNestedAcquire
}

// Query runs a query on a pooled connection. The rows hold that connection until they close,
// so the caller counts as holding one for as long as they are open. A cursor is one of this
// pool's three connection-holders - a transaction, an open cursor, and a connection taken
// with Acquire (the durable append's withRoomLock, marked with HoldsConnection) - and work
// done inside the loop - a publish, a follower lookup, a write per row - is exactly the shape
// that wedges the pool. Rows that a decorator answers are marked the same way, outside whatever
// the decorator wraps them in, so rows that end a transaction of the decorator's own when they
// close end it before the mark clears.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	rows, err := p.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	release := hold(ctx)
	if release == nil {
		return rows, nil
	}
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
		return errRow{err: err}
	}
	return p.conn.QueryRow(ctx, sql, args...)
}

// Exec runs a statement on a pooled connection.
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := p.guard(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return p.conn.Exec(ctx, sql, args...)
}

// Acquire takes a pooled connection the caller holds until it releases it.
func (p *Pool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.Acquire(ctx)
}

// AcquireFunc runs fn with a pooled connection.
func (p *Pool) AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error {
	if err := p.guard(ctx); err != nil {
		return err
	}
	return p.conn.AcquireFunc(ctx, fn)
}

// AcquireAllIdle takes every idle connection the pool's Conn gives. A decorator may give none, as
// the past-time reads' gives none under a cut, where Acquire is refused: its only caller is a test.
func (p *Pool) AcquireAllIdle(ctx context.Context) []*pgxpool.Conn {
	if err := p.guard(ctx); err != nil {
		return nil
	}
	return p.conn.AcquireAllIdle(ctx)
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
	return p.conn.CopyFrom(ctx, table, columns, source)
}

// SendBatch runs a batch on a pooled connection.
func (p *Pool) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := p.guard(ctx); err != nil {
		return errBatchResults{err: err}
	}
	return p.conn.SendBatch(ctx, batch)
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

// Begin opens a transaction and marks the request as holding one (Conn's Begin).
func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.Begin(ctx)
}

// BeginTx opens a transaction with options and marks the request as holding one (Conn's BeginTx).
// Each of the two runs the guard itself rather than one calling the other, so a refusal records
// the caller that asked for the transaction rather than Begin's own frame.
func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.BeginTx(ctx, options)
}

// BeforeCommit is a step every transaction a request opens takes just before its COMMIT, inside
// that transaction, so what it writes commits with the request's own write or not at all. An
// error from it rolls the transaction back, and Commit returns that error.
type BeforeCommit func(ctx context.Context, tx pgx.Tx) error

type beforeCommitKey struct{}

// WithBeforeCommit returns ctx carrying step, which every transaction this pool opens under ctx,
// or a context derived from it, takes before it commits (BeforeCommit). A keyed write marks its
// Idempotency-Key committed this way, in the transaction of the write itself (api/request_keys.go).
// A transaction already failed when its caller commits it skips the step: pgx answers that commit
// with its own rollback error, as it would without one.
func WithBeforeCommit(ctx context.Context, step BeforeCommit) context.Context {
	return context.WithValue(ctx, beforeCommitKey{}, step)
}

// WithoutBeforeCommit returns ctx with the step taken off, for a transaction of a request's that
// writes none of the request's own work: the document rooms' conditional-edit queue takes its
// bookkeeping transaction this way (docs.Service.admitConditionalEdit), since it commits before
// the request's write and a crash between the two must leave the key for the repeat to run rather
// than answer it KEY_COMMITTED for a write nobody made. The writing check's events log opens the
// transaction of each row with it (Store.InsertWritingCheckEvent): the row is the check's record
// of the request's write and no part of that write, so its transaction must not take the step
// that marks the request's key committed.
func WithoutBeforeCommit(ctx context.Context) context.Context {
	return context.WithValue(ctx, beforeCommitKey{}, BeforeCommit(nil))
}

// trackedTx clears the caller's mark however the transaction ends, and takes the caller's
// BeforeCommit step before it commits. Callers commit and then run a deferred rollback; the
// release absorbs that second call. Either part may be absent: a context the pool does not track
// has no mark, and one with no step commits as it is.
type trackedTx struct {
	pgx.Tx
	release      func()
	beforeCommit BeforeCommit
}

func (t *trackedTx) Commit(ctx context.Context) error {
	defer t.end()
	if t.beforeCommit != nil && t.Tx.Conn().PgConn().TxStatus() == 'T' {
		if err := t.beforeCommit(ctx, t.Tx); err != nil {
			_ = t.Tx.Rollback(ctx)
			return err
		}
	}
	return t.Tx.Commit(ctx)
}

func (t *trackedTx) Rollback(ctx context.Context) error {
	defer t.end()
	return t.Tx.Rollback(ctx)
}

// end clears the caller's mark, when the pool tracks one.
func (t *trackedTx) end() {
	if t.release != nil {
		t.release()
	}
}

type errRow struct {
	err error
}

func (r errRow) Scan(...any) error { return r.err }

// errBatchResults carries a refusal through the batch surface, which has no error return of
// its own: every result the caller reads is the refusal, and the refused batch begins no
// transaction.
type errBatchResults struct {
	err error
}

func (b errBatchResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, b.err }
func (b errBatchResults) Query() (pgx.Rows, error)         { return nil, b.err }
func (b errBatchResults) QueryRow() pgx.Row                { return errRow{err: b.err} }
func (b errBatchResults) Close() error                     { return b.err }
func (b errBatchResults) Tx() pgx.Tx                       { return nil }
