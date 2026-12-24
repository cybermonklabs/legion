package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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

	"github.com/sjawhar/envoy/poolguard"
)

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
		"error", poolguard.ErrNestedAcquire, "stack", string(debug.Stack()))
}

// Pool is the shared Dispatch connection pool. Every way it hands out a connection refuses one
// asked for while the caller already holds one; see poolguard.ErrNestedAcquire. The pgx pool is private
// so no caller can reach past the refusal.
//
// Pool sends each statement, and hands out each connection of the shared pool, through its Conn:
// the pgx pool's own, under each decorator the pool was opened with (WithDecorator). With no
// decorator, each statement goes as the caller wrote it. A decorator may bind a statement, send it
// otherwise or refuse it: the past-time reads' decorator (asof.WithCutDecorator) binds each
// statement under a context that carries a cut to that cut, and refuses each connection that the
// pool hands out under it, the ones Hijack and Dedicated dial beside it among them
// (contextChecker). Each exported method that sends a statement or hands out a connection runs the
// nested-acquire guard before it calls its Conn, so a held connection is refused whatever a
// decorator would do: each answers poolguard.ErrNestedAcquire but AcquireAllIdle, which then hands
// out none, and the first refusal at each call site logs a stack that names the caller
// (logRefusal).
//
// Pool names no feature. It holds no purpose pool, and no method of it opens, returns or reports
// one: each purpose pool is declared outside store (Purpose) and opened beside this pool through a
// PurposePool, which its owner closes. A statement sent through a purpose pool goes through none
// of this pool's decorators, unless its user serves it under them (WithSameDecorators).
type Pool struct {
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

// PoolOption is a choice that NewPool makes of the Pool it returns, and that Open makes of the Pool
// it wraps (OpenOption).
type PoolOption func(*poolOptions)

type poolOptions struct {
	decorators []Decorator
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

type contextChecker interface {
	CheckContext(ctx context.Context, method string) error
}

// NewPool wraps an open pgx pool, under the decorators that opts give (WithDecorator). The pool's
// opener chose its size and its idle time, so NewPool takes none of Open's choices of them
// (OpenOption).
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

func (p *Pool) checkContext(ctx context.Context, method string) error {
	for _, checker := range p.checkers {
		if err := checker.CheckContext(ctx, method); err != nil {
			return err
		}
	}
	return nil
}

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
	beforeCommit := beforeCommitOf(ctx)
	if !poolguard.Tracked(ctx) && beforeCommit == nil {
		return tx, nil
	}
	return &trackedTx{Tx: tx, release: poolguard.Hold(ctx), beforeCommit: beforeCommit}, nil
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
// the DSN another repository's URL builder writes. The budget grew from 16 to 64 because a
// request takes a connection per statement one after another (an issue read once took six
// statements, two more when the issue had documents, two more when it had open asks, and one per
// artifact; it now takes two batches),
// so under ~240 agent requests a minute the API held all sixteen and every other request waited
// seconds for one. The shared pool keeps 51 of those 64 connections: 8 are the two GitHub GraphQL
// lanes' pools, which package ratelimit declares (ratelimit.GraphQLLanePoolSize), so the session
// that holds a GraphQL read's slot is a lane's, never one a request waits for; 4 are the delivery
// relay's pool, which package outbox declares (outbox.RelayPoolSize), so a relay's statements
// queue behind no request; and 1 is the health probe's retirement allowance
// (HealthRetirementAllowance), so a process holds a retiring health backend beside its
// replacement without opening more in all.
// The database bounds it from above. Dispatch's database is the gcp:Dispatch
// component's Cloud SQL Postgres instance, whose default max_connections follows its tier's
// memory (https://cloud.google.com/sql/docs/postgres/flags, max_connections), and every server
// pod opens up to testlimits.ConnectionsPerProcess. During a roll, every pod that holds
// connections (the replicas, the surge pod and pods still terminating, for up to their grace
// period) times that sum must fit in max_connections less PostgreSQL's 3 superuser-reserved
// slots, so raising a pool or the pod count is checked against it: read SHOW max_connections on
// the instance before raising either. A new purpose pool, or a new permanent caller of the
// listener pool (Hijack, Dedicated), goes into testlimits.ConnectionsPerProcess with it.
const SharedPoolSize = 51

// ErrPoolClosed is a connection asked for after the pool was released.
var ErrPoolClosed = errors.New("connection pool is closed")

// Purpose declares a purpose pool: a pool of its own beside the shared pool, for work that must
// not wait for the shared pool's connections, or must not hold one of them for long. The package
// that uses it declares it outside store (docs.RoomsPurpose, events.HorizonPurpose and the others;
// cmd/dispatch's for the health probe, the leases and the listeners), the package that sets each
// number argues it, and the pool opens through a PurposePool, the one way store opens one.
// SharedPurpose, store's own, names no purpose pool but the shared pool, which Open opens.
type Purpose struct {
	Name            string
	Size            int32
	MinSize         int32
	ApplicationName string
	Settings        map[string]string
	KeepOpen        bool
	noAcquirePing   bool
}

// PurposePool is a purpose pool (Purpose) beside a shared pool, on its database: opened on demand,
// at its first Open, from a copy of the shared pool's configuration, and closed by its owner: the
// caller that made it, or the one it hands the pool to (LeaseCallers). The copy keeps the shared
// pool's tracer, its AfterConnect and its runtime parameters, so the pool's connections give back a
// large statement's arguments on release (argumentReleaser), scan timestamps in UTC and carry
// sessionSettings, as the shared pool's do, and keeps any MaxConnIdleTime and HealthCheckPeriod
// configured on the shared pool (WithMaxConnIdleTime). A statement sent on the opened pool goes
// through neither the shared pool's nested-acquire guard (poolguard.ErrNestedAcquire), since a
// connection that belongs to no shared-pool caller cannot close the cycle the guard prevents, nor
// its decorators. A user that serves under them either wraps the opened pool in NewPool with
// WithSameDecorators or serves it through a route of the shared pool (Route), whose calls have
// passed the guard and every decorator above the route.
type PurposePool struct {
	base   *Pool
	spec   Purpose
	mu     sync.Mutex
	pool   *pgxpool.Pool
	closed atomic.Bool
}

// NewPurposePool declares spec's pool beside base. It opens nothing: the pool opens at its first
// Open.
func NewPurposePool(base *Pool, spec Purpose) *PurposePool {
	return &PurposePool{base: base, spec: spec}
}

// Open is the pool, opened at the first call: sized at the Purpose's Size, copied from the shared
// pool's configuration, sending the Purpose's Settings, and named its ApplicationName in
// pg_stat_activity where it gives one. Every call answers the same pool, and every call from the
// moment Close begins answers ErrPoolClosed.
func (p *PurposePool) Open() (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed.Load() {
		return nil, ErrPoolClosed
	}
	if p.pool != nil {
		return p.pool, nil
	}
	config := p.base.Config()
	config.MaxConns = p.spec.Size
	config.MinConns = 0
	if p.spec.KeepOpen {
		config.MinConns = config.MaxConns
	}
	config.MinIdleConns = 0
	if p.spec.ApplicationName != "" || len(p.spec.Settings) > 0 {
		if config.ConnConfig.RuntimeParams == nil {
			config.ConnConfig.RuntimeParams = make(map[string]string)
		}
		maps.Copy(config.ConnConfig.RuntimeParams, p.spec.Settings)
		if p.spec.ApplicationName != "" {
			config.ConnConfig.RuntimeParams["application_name"] = p.spec.ApplicationName
		}
	}
	if p.spec.noAcquirePing {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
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
// Close does nothing. An owner of several pools closes them together (ClosePurposePools).
func (p *PurposePool) Close() {
	ClosePurposePools(p)
}

// ClosePurposePools closes pools and returns once every connection in use of each pool it marked has
// come back; a pool an earlier close marked is that close's to wait for.
// It marks every pool closed before it waits on any, so Open answers ErrPoolClosed for each of them
// from then on, also while an Open of one is still under way. Then each pool closes on its own,
// all at once: it takes the pool an Open made, once that Open has returned, and closes it,
// refusing an Acquire as the close begins (pgxpool.Pool.Close), also one on a pool its caller
// opened earlier. So while one pool's Open or close is under way the others take no new work: a
// shutdown that closes an owner's pools starts nothing it would then wait for. A pool never
// opened, or one an earlier close marked, has nothing to close.
func ClosePurposePools(pools ...*PurposePool) {
	marked := make([]*PurposePool, 0, len(pools))
	for _, p := range pools {
		if p.closed.CompareAndSwap(false, true) {
			marked = append(marked, p)
		}
	}
	var closing sync.WaitGroup
	for _, p := range marked {
		closing.Go(func() {
			p.mu.Lock()
			pool := p.pool
			p.mu.Unlock()
			if pool != nil {
				pool.Close()
			}
		})
	}
	closing.Wait()
}

// SharedPurpose is the shared pool in the terms a test process's connection budget scales pools
// in (NewBudget): SharedPoolSize connections, never fewer than two. A caller that holds a
// connection asks for no second one on the same context (poolguard.ErrNestedAcquire), except the
// decisions step, which holds one for its session lock while its pass's statements and
// transactions take another, one at a time (docs.DecisionStep, acquireStepConn), and the two index
// builds, the search index build and the meaning-vector index build (BuildMeaningVectorIndexes),
// whose lock watch reads on a second while their builds run on the first. The watch runs
// independently while a build's statement runs, and a holder's diagnosis after a timed-out wait
// acquires the second only within a bound (searchIndexWatchConn, which both builds use), so two
// connections serve every caller. Open opens the shared pool at the size a budget gives it
// (WithBudget); no PurposePool opens it.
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

// Hijack returns one connection of its own for LISTEN, from dial, the process's listener pool
// (cmd/dispatch's listenPurpose), hijacked as soon as it is opened, so it holds no connection of shared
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
// (poolguard.ErrNestedAcquire) for the reason the purpose pools are: a connection that belongs to no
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
	pool    LeasePool
	purpose *PurposePool
	size    int
	// mu guards the reserved names and the exit deadline ArmExit sets: the server takes the
	// names one at a time from the goroutine that wires it, and a caller reserving from a
	// goroutine of its own must not be lost from the count.
	mu       sync.Mutex
	reserved []string
	exit     time.Time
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

// Close closes the pgx pool the Pool serves, the shared pool or a purpose pool's
// (WithSameDecorators), and returns once every connection in use has come back. A purpose pool's
// owner closes it through its PurposePool (PurposePool.Close), never through a Pool that serves it.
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

func (p *Pool) guard(ctx context.Context) error {
	if err := poolguard.Check(ctx); err != nil {
		logRefusal()
		return err
	}
	return nil
}

// Query runs a query on a pooled connection. The rows hold that connection until they close,
// so the caller counts as holding one for as long as they are open. A cursor is one of this
// pool's three connection-holders - a transaction, an open cursor, and a connection taken
// with Acquire (the durable append's withRoomLock, marked with HoldsConnection) - and work
// done inside the loop - a publish, a follower lookup, a write per row - is exactly the shape
// that wedges the pool.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	rows, err := p.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if !poolguard.Tracked(ctx) {
		return rows, nil
	}
	return &trackedRows{Rows: rows, release: poolguard.Hold(ctx)}, nil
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
			return &BeforeCommitError{Err: err}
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
