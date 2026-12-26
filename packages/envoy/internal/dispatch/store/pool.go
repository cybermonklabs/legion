package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/poolguard"
)

var loggedSites sync.Map

func logRefusal() {
	var caller [1]uintptr
	if runtime.Callers(4, caller[:]) == 0 {
		return
	}
	if _, seen := loggedSites.LoadOrStore(caller[0], struct{}{}); seen {
		return
	}
	slog.Error("dispatch: second pooled connection requested while one is held",
		"error", poolguard.ErrNestedAcquire, "stack", string(debug.Stack()))
}

type Pool struct {
	pool        *pgxpool.Pool
	roles       roles.Set
	poolSizes   effectivePoolSizes
	baseAppName string
	// mu guards the separate pools (rooms, roomAppends, health, listen, leases, outbox,
	// compaction, textTrees, horizon and the GitHub GraphQL lanes) and leaseCallers, so that each
	// one's creation and this pool's close take one lock and a caller that loses the race is told
	// the pool is closed rather than opening one nothing will ever close. It also guards
	// leaseExit, closed, healthClosed and healthRetirements, and each healthRetirementsDone.Add,
	// which releaseOrRetireHealthConn makes in the same hold of mu that counts the retirement.
	mu          sync.Mutex
	rooms       *pgxpool.Pool
	roomAppends *pgxpool.Pool
	health      *pgxpool.Pool
	// healthRetirements is how many failed health connections are finishing cleanup outside the
	// health pool (finishHealthRetirement), never more than healthRetirementAllowance.
	// healthRetirementsDone counts the same retirements: releaseOrRetireHealthConn adds each one
	// under mu before Hijack frees its pool permit, and the retirement marks it done once
	// BeforeClose, Close and PgConn.CleanupDone have finished, so Close waits on it.
	healthRetirements     int
	healthRetirementsDone sync.WaitGroup
	listen                *pgxpool.Pool
	leases                *pgxpool.Pool
	// leaseCallers is the registry Leases hands out, holding the reservations of the lease
	// pool above: one registry per pool, so every caller's reservation is counted together.
	leaseCallers          *LeaseCallers
	leaseExit             time.Time
	outbox                *pgxpool.Pool
	compaction            *pgxpool.Pool
	textTrees             *pgxpool.Pool
	horizon               *pgxpool.Pool
	githubGraphQLBulk     *pgxpool.Pool
	githubGraphQLTargeted *pgxpool.Pool
	githubGraphQLSlots    map[graphQLSlotKey]chan struct{}
	githubGraphQLHolders  [2][githubGraphQLLanePoolSize]int64
	githubGraphQLWaits    *metrics.Counter
	// relay is the delivery relay's pool (OpenRelay), read without mu by every statement the
	// relay mark routes (pgxFor) and written once, under mu, by the boot that opens it: a lock
	// taken per statement would queue every caller of this pool behind every other.
	relay atomic.Pointer[pgxpool.Pool]
	// ensuredTextTreeVersions is the display-tree versions this database is known to have a
	// partition of text_trees for (InsertTextTrees), made on first use and guarded by mu
	// (textTreeVersions), so every way of building a Pool - Open, NewPool, a literal - has one. The
	// pool TextTrees wraps shares it, so it is one set per database a process opens, not one per
	// wrapper.
	ensuredTextTreeVersions *ensuredVersions
	// closed refuses every separate pool but the health probe's from the moment Close begins
	// (separate); healthClosed refuses that one too, once Close has closed every other pool
	// (healthPool).
	closed       bool
	healthClosed bool
}

// NewPool wraps an open pgx pool with all roles, whose separate pools open at the default sizes.
func NewPool(pool *pgxpool.Pool) *Pool {
	return &Pool{
		pool:        pool,
		roles:       roles.All,
		poolSizes:   PoolSizes{}.effective(roles.All),
		baseAppName: pool.Config().ConnConfig.RuntimeParams["application_name"],
	}
}

func (p *Pool) Sizes() PoolLimits { return p.poolSizes.limits() }

// textTreeVersions is p's set of ensured display-tree versions, which it makes on first use.
func (p *Pool) textTreeVersions() *ensuredVersions {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ensuredTextTreeVersions == nil {
		p.ensuredTextTreeVersions = &ensuredVersions{versions: map[int]struct{}{}}
	}
	return p.ensuredTextTreeVersions
}

// sharedPoolSize is the default shared pool size. pgx's default,
// max(4, NumCPU), was four on production's one Fargate task at cpu="512", and a connection per
// blocked writer is all it takes to starve everything else: with four writers parked on one
// issue's row lock, a read of an unrelated issue waited the whole seventeen seconds the lock
// was held, where sixteen connections served 3,853 such reads at a four-millisecond median.
// The ceiling is picked here rather than derived from the task's CPU allotment or read out of
// the DSN another repository's URL builder writes. The default is 51: 64, less the delivery
// relay's pool, the GitHub GraphQL lanes' connections and the health retirement allowance, so that
// ConnectionsPerProcess holds them without growing for them. A request takes a connection for
// each statement in turn. At about 240 agent requests a minute, a pool of sixteen runs out of
// connections and other requests wait seconds for one.
// The database bounds it from above. Dispatch's database is the gcp:Dispatch
// component's Cloud SQL Postgres instance, whose default max_connections follows its tier's
// memory (https://cloud.google.com/sql/docs/postgres/flags, max_connections), and every server
// pod opens up to ConnectionsFor of its roles at its pool sizes (ConnectionsPerProcess for all at
// the defaults). During a roll, every pod that holds connections (the replicas, the surge pod and
// pods still terminating, for up to their grace period) times that sum must fit in
// max_connections less PostgreSQL's 3 superuser-reserved slots, so raising a pool
// or the pod count is checked against it: read SHOW max_connections on the instance before
// raising either. The pool table counts every pool and every production listener.
const sharedPoolSize = 64 - healthRetirementAllowance - relayPoolSize - 2*githubGraphQLLanePoolSize

const githubGraphQLLanePoolSize = 4

const RoomsPoolSize = 4

const roomsApplicationName = "dispatch-rooms"

const roomAppendsPoolSize = 8

const roomAppendsApplicationName = "dispatch-room-appends"

const healthPoolSize = 1

const healthRetirementAllowance = 1

const healthApplicationName = "dispatch-health"

const healthProbeTimeout = 2 * time.Second

const HealthProbeTimeout = healthProbeTimeout

var ErrPoolClosed = errors.New("connection pool is closed")

func (p *Pool) Rooms() (*pgxpool.Pool, error) {
	return p.separate(&p.rooms, roomsPool, nil)
}

func (p *Pool) RoomAppends() (*pgxpool.Pool, error) {
	return p.separate(&p.roomAppends, roomAppendsPool, nil)
}

func (p *Pool) Healthy(ctx context.Context) (int, error) {
	return p.HealthyOn(ctx, clock.Real())
}

func (p *Pool) HealthyOn(ctx context.Context, c clock.Clock) (int, error) {
	return p.HealthyOnBy(ctx, c, clock.Deadline{})
}

func (p *Pool) HealthyOnBy(ctx context.Context, c clock.Clock, d clock.Deadline) (int, error) {
	if c == nil {
		c = clock.Real()
	}
	health, err := p.healthPool()
	if err != nil {
		return 0, err
	}
	ctx, cancel := d.WithTimeout(c, ctx, healthProbeTimeout)
	defer cancel()
	return p.readSchemaVersion(ctx, health)
}

func (p *Pool) HealthyWithin(ctx context.Context, bound time.Duration) (int, error) {
	health, err := p.healthPool()
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return p.readSchemaVersion(ctx, health)
}

func (p *Pool) PingHealthWithin(ctx context.Context, bound time.Duration) error {
	health, err := p.healthPool()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return p.runHealthProbe(ctx, health, func(ctx context.Context, conn *pgxpool.Conn) error {
		_, err := conn.Exec(ctx, "select 1")
		return err
	})
}

func (p *Pool) readSchemaVersion(ctx context.Context, health *pgxpool.Pool) (int, error) {
	var version int
	err := p.runHealthProbe(ctx, health, func(ctx context.Context, conn *pgxpool.Conn) error {
		return conn.QueryRow(ctx, "select coalesce(max(version), 0)::bigint from schema_migrations").Scan(&version)
	})
	if err != nil {
		return 0, err
	}
	return version, nil
}

func (p *Pool) runHealthProbe(ctx context.Context, health *pgxpool.Pool, probe func(context.Context, *pgxpool.Conn) error) error {
	for attempt := range 2 {
		conn, err := health.Acquire(ctx)
		if err != nil {
			return err
		}
		err = probe(ctx, conn)
		closed := conn.Conn().IsClosed()
		p.releaseOrRetireHealthConn(health, conn)
		if err == nil || attempt > 0 || !closed || ctx.Err() != nil {
			return err
		}
	}
	return nil
}

func (p *Pool) releaseOrRetireHealthConn(health *pgxpool.Pool, conn *pgxpool.Conn) {
	pgxConn := conn.Conn()
	pgConn := pgxConn.PgConn()
	if !pgxConn.IsClosed() && !pgConn.IsBusy() && pgConn.TxStatus() == 'I' {
		conn.Release()
		return
	}
	if raw := rawHealthConn(pgConn.Conn()); raw != nil {
		_ = raw.Close()
	}

	p.mu.Lock()
	if p.healthRetirements >= healthRetirementAllowance {
		p.mu.Unlock()
		conn.Release()
		return
	}
	p.healthRetirements++
	p.healthRetirementsDone.Add(1)
	beforeClose := health.Config().BeforeClose
	p.mu.Unlock()

	hijacked := conn.Hijack()
	go p.finishHealthRetirement(hijacked, beforeClose)
}

func (p *Pool) finishHealthRetirement(conn *pgx.Conn, beforeClose func(*pgx.Conn)) {
	defer func() {
		p.mu.Lock()
		p.healthRetirements--
		p.mu.Unlock()
		p.healthRetirementsDone.Done()
	}()
	if beforeClose != nil {
		beforeClose(conn)
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	_ = conn.Close(closeCtx)
	cancel()
	<-conn.PgConn().CleanupDone()
}

func rawHealthConn(conn net.Conn) net.Conn {
	type netConner interface{ NetConn() net.Conn }
	for conn != nil {
		wrapped, ok := conn.(netConner)
		if !ok {
			return conn
		}
		inner := wrapped.NetConn()
		if inner == nil || inner == conn {
			return conn
		}
		conn = inner
	}
	return nil
}

const listenerPoolSize = 1

// Listener returns one connection of its own for LISTEN, from a one-connection pool opened from the
// shared pool's configuration and hijacked, so it holds no shared connection. The caller closes it.
// Use Dedicated for a production listener so its role and application name are set.
func (p *Pool) Listener(ctx context.Context) (*pgx.Conn, error) {
	if err := refuseAtCut(ctx, "Listener"); err != nil {
		return nil, err
	}
	listen, err := p.listenerPool()
	if err != nil {
		return nil, err
	}
	conn, err := listen.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return conn.Hijack(), nil
}

// Dedicated returns one connection of its own, as Listener does, that pg_stat_activity names
// applicationName. The caller closes it. It is outside the nested-acquire guard
// (poolguard.ErrNestedAcquire) for the reason the other separate pools are: a connection that belongs to no
// shared-pool caller cannot close the cycle the guard prevents, so a request holding one of the
// shared pool's transactions may use one. The hub and room-sync sender keep their exact names
// because room sync discovers members by prefix. Other production listeners and the test hooks
// include the shared pool's application name, if set.
func (p *Pool) Dedicated(ctx context.Context, applicationName string) (*pgx.Conn, error) {
	if err := refuseAtCut(ctx, "Dedicated"); err != nil {
		return nil, err
	}
	if kind, known := listenerKind(applicationName); known {
		if err := poolTable[kind].checkRoles(p.roles); err != nil {
			return nil, err
		}
		if kind != hubListener && kind != roomSyncSenderListener {
			applicationName = p.applicationName(applicationName)
		}
	} else if applicationName == TestHooksListenerApplicationName {
		row := PoolRow{Name: "listener: test hooks", Roles: roles.All}
		if err := row.checkRoles(p.roles); err != nil {
			return nil, err
		}
		applicationName = p.applicationName(applicationName)
	}
	conn, err := p.Listener(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `select set_config('application_name', $1, false)`, applicationName); err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
		return nil, fmt.Errorf("name the connection %s: %w", applicationName, err)
	}
	return conn, nil
}

// LeasePoolSize counts one connection for each concurrent worker lease caller, including
// separate work and renewal callers for renewable holds. Search-items and BM25 run in one
// goroutine on one reservation; BM25 samples load on the shared pool because its reservation
// holds the search-items-fill session lock for the pass.
// A role set without worker has no callers and opens no lease connection.
const LeasePoolSize = 51

// Leases is the registry of the lease pool's callers. A periodic maintenance loop takes the
// connection it holds its lease on here, so that only one process runs each pass
// (duty.Exclusive): the lease is a session-level advisory lock, so it lives on one connection for
// the length of the pass and dies with it; a connection of the shared pool held that long would
// be one fewer for every request, and a pass that then read through the shared pool - which is
// what a pass does - would be a caller holding two of its connections (poolguard.ErrNestedAcquire). The
// intakes - the delivery intakes and the Legion state intake - and the keyword fill take and renew
// their holds here too (duty.Hold), so a renewal never waits behind a request for a shared
// connection, and the keyword fill writes its batches here beside its hold.
//
// The registry is available before its database pool opens. Every call returns
// the same registry, so all reservations count in the same place.
func (p *Pool) Leases() (*LeaseCallers, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if err := poolTable[leasesPool].checkRoles(p.roles); err != nil {
		return nil, err
	}
	if p.leaseCallers == nil {
		p.leaseCallers = NewLeaseCallers(p.roles)
		p.leaseCallers.pool.owner.Store(p)
	}
	return p.leaseCallers, nil
}

func (p *Pool) UseLeaseCallers(c *LeaseCallers) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	if c == nil {
		return errors.New("attach the lease callers: no registry given")
	}
	if c.roles != p.roles {
		return fmt.Errorf("attach the lease callers: registry roles %s differ from pool roles %s", c.roles, p.roles)
	}
	if p.leaseCallers != nil && p.leaseCallers != c {
		return errors.New("attach the lease callers: the pool already has a registry")
	}
	if !c.pool.owner.CompareAndSwap(nil, p) && c.pool.owner.Load() != p {
		return errors.New("attach the lease callers: the registry already belongs to a different pool")
	}
	p.leaseCallers = c
	return nil
}

func (p *Pool) openLeases() (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if LeaseCallersFor(p.roles) == 0 {
		return nil, fmt.Errorf("%w: pool lease has no caller for roles %s", ErrPoolOutsideRoles, p.roles)
	}
	opened, err := p.openSeparateForRoleLocked(&p.leases, poolTable[leasesPool], p.poolSizes[leasesPool], nil)
	if err == nil {
		p.leaseCallers.pool.opened.Store(opened)
	}
	return opened, err
}

// LeaseCallers is the lease pool handed out as reservations, one per caller that can be inside a
// lease or a hold statement at the same moment.
//
// What it counts is the reservations taken, not the goroutines that use them: For hands every
// name the same pool, so a caller that reserves once and then runs a second goroutine on the
// reservation, and a reservation passed to a second consumer, are both outside what Complete can
// see.
type LeaseCallers struct {
	roles roles.Set
	pool  LeasePool
	raw   RawLeasePool
	// mu guards the reserved names, including reservations from separate goroutines.
	mu       sync.Mutex
	reserved []string
}

// NewLeaseCallers creates a registry that can reserve names before a database opens.
func NewLeaseCallers(set roles.Set) *LeaseCallers {
	c := &LeaseCallers{roles: set}
	c.raw.leases = &c.pool
	return c
}

// For reserves a connection for name and returns the lazy handle used to take
// it. Each caller that can hold a connection while another does needs its own
// name, so a repeated reservation is refused. The handle tracks callbacks run
// under duty.Exclusive so serving shutdown can stop waiting for them.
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
// These callers use the raw pool (RawLeasePool), which tracks nothing: shutdown joins their
// workers before closing the pool, and hold statements are not leased callbacks.
func (c *LeaseCallers) ForAll(names ...string) (*RawLeasePool, error) {
	if len(names) == 0 {
		return nil, errors.New("reserve the lease pool: no caller named")
	}
	for _, name := range names {
		if _, err := c.For(name); err != nil {
			return nil, fmt.Errorf("reserve the lease pool for %s: %w", name, err)
		}
	}
	return &c.raw, nil
}

func (c *LeaseCallers) Reserved() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reserved)
}

// Complete checks that the reservations and the declared callers are the same set, and names the
// difference when they are not. The process checks this before opening the database and starting
// any loop, and refuses to serve on its error: a caller short of a connection waits for one for as
// long as the longest pass, which is minutes for the compaction, and a connection short of a
// caller is one the process counts (ConnectionsFor) and nothing uses. It checks the declared
// callers, not the pool's size, so it holds in a test process whose connection budget opened the
// pool smaller (ScaledPoolSizes) too: what it checks is the wiring a deployment runs, and that
// process's callers take turns at the connections its budget left them.
func (c *LeaseCallers) Complete(declared []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var missing, undeclared []string
	for i, name := range declared {
		if !slices.Contains(c.reserved, name) && !slices.Contains(declared[:i], name) {
			missing = append(missing, name)
		}
	}
	for _, name := range c.reserved {
		if !slices.Contains(declared, name) {
			undeclared = append(undeclared, name)
		}
	}
	if len(missing) == 0 && len(undeclared) == 0 {
		return nil
	}
	return fmt.Errorf("lease callers for roles %s: %d reserved, %d declared; reserved: %q; missing: %q; undeclared: %q",
		c.roles, len(c.reserved), len(declared), c.reserved, missing, undeclared)
}

// LeasePool is the handle For returns. It opens the lease pool on demand, once the registry is
// attached to a Store's Pool. SQL runs on an acquired connection; duty.Exclusive registers that
// connection while running its pass.
type LeasePool struct {
	owner  atomic.Pointer[Pool]
	opened atomic.Pointer[pgxpool.Pool]

	mu         sync.Mutex
	exitPassed bool
	active     map[*pgxpool.Conn]leasePass
}

type leasePass struct {
	ctx      context.Context
	detached *pgx.Conn
}

func (p *LeasePool) Pool() (*pgxpool.Pool, error) {
	if opened := p.opened.Load(); opened != nil {
		return opened, nil
	}
	owner := p.owner.Load()
	if owner == nil {
		return nil, errors.New("open the lease pool: the caller registry is not attached to a database pool")
	}
	return owner.openLeases()
}

func (p *LeasePool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	pool, err := p.Pool()
	if err != nil {
		return nil, err
	}
	return pool.Acquire(ctx)
}

func (p *LeasePool) Stat() *pgxpool.Stat {
	pool, err := p.Pool()
	if err != nil {
		return nil
	}
	return pool.Stat()
}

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
		pass.detached = conn.Hijack()
		p.active[conn] = pass
	}
}

type RawLeasePool struct {
	leases *LeasePool
}

func (p *RawLeasePool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	return p.leases.Acquire(ctx)
}

func (p *RawLeasePool) Stat() *pgxpool.Stat {
	return p.leases.Stat()
}

func (p *RawLeasePool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	pool, err := p.leases.Pool()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return pool.Exec(ctx, sql, args...)
}

func (p *RawLeasePool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	pool, err := p.leases.Pool()
	if err != nil {
		return errRow{err: err}
	}
	return pool.QueryRow(ctx, sql, args...)
}

func (p *RawLeasePool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	pool, err := p.leases.Pool()
	if err != nil {
		return nil, err
	}
	return pool.Query(ctx, sql, args...)
}

func (p *RawLeasePool) Begin(ctx context.Context) (pgx.Tx, error) {
	return p.BeginTx(ctx, pgx.TxOptions{})
}

func (p *RawLeasePool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	pool, err := p.leases.Pool()
	if err != nil {
		return nil, err
	}
	return pool.BeginTx(ctx, options)
}

// outboxPoolSize bounds the pool the events outbox reads and records events through, and takes
// and renews its publisher hold on (duty.Hold). The outbox's scan is one goroutine that runs one
// statement at a time and closes each cursor before its next statement, and the hold's renewal
// runs beside it on a goroutine of its own, so two connections are every connection it can use: a
// renewal never waits behind a batch's statement, which may take up to the five seconds a batch's
// record is allowed, five times the hold's one second between renewals.
const outboxPoolSize = 2

// registryPoolSize bounds the pool processes.Register opens (Pool.RegistryConfig) to register and
// stamp this process's row. The pool is separate from the shared pool but counts toward
// ConnectionsPerProcess.
const registryPoolSize = 1

func RegistryPoolSize() int32 { return registryPoolSize }

// ListenerConnections counts the production listener rows for all roles. The test hooks'
// fan-out is not included because production never enables it.
const ListenerConnections = int(poolKindCount - hubListener)

// HNSWFreezeConnections counts the one direct per-pass connection on which hnswfreeze
// reads the catalog and vacuums heaps. It is separate from both the lease and request pools,
// and remains one connection at every test budget. Only a process whose roles run the HNSW freeze
// opens it (the pool table's row "HNSW freeze").
const HNSWFreezeConnections = 1

// HealthRetirementConnections is the health retirement allowance (healthRetirementAllowance) as
// ConnectionsPerProcess counts it: backends of failed health connections still closing beside the
// health pool's own, which no pool's size holds, so no pool's gauge carries them.
const HealthRetirementConnections = healthRetirementAllowance

// ConnectionsPerProcess is the connection budget for a process running all roles at their default
// sizes, ConnectionsFor of all roles: every pool's size - the shared, rooms, room-appends, health,
// lease, outbox, delivery relay, compaction, display-tree-fill and GitHub GraphQL pools, the
// registry's own pool (processes.Register) and the event horizon's (Horizon) - the one-backend
// health retirement allowance (healthRetirementAllowance) for a retiring health backend
// overlapping a replacement, the listener connections it may hold at once (ListenerConnections),
// which the listener pool dials and hands off rather than holds, and the HNSW freeze's direct
// connection (HNSWFreezeConnections). Transient PostgreSQL cancel sockets are not server backends
// and are outside this count. A process given larger sizes opens more; ConnectionsFor gives the
// demand of other role sets and sizes. A test process given DISPATCH_TEST_POOL_BUDGET opens at
// most that budget instead (ScaledPoolSizes). The server's start check multiplies ConnectionsFor
// of its roles at its pool sizes by DISPATCH_CONNECTION_PROCESSES and refuses to start when the
// product passes
// DISPATCH_CONNECTION_BUDGET (cmd/dispatch, collectConnectionBudget). One connection is not in
// it: while a migration runs, the migration runner's lock watch (pgmigrate's Locking.watchExec)
// dials a connection of its own beside the migration's, to read what the migration's backend
// waits for, and closes it when the migration's statement returns. So the infra component's
// connection budget counts the lock watch as a process kind of its own, of one connection, beside
// the server's processes.
const ConnectionsPerProcess = sharedPoolSize + RoomsPoolSize + roomAppendsPoolSize + healthPoolSize + healthRetirementAllowance + LeasePoolSize + outboxPoolSize + relayPoolSize + compactionPoolSize + textTreePoolSize + registryPoolSize + horizonPoolSize + ListenerConnections + HNSWFreezeConnections + 2*githubGraphQLLanePoolSize

// PoolLimits is how many connections each of a Dispatch process's own pools may hold: the shared
// pool and the separate pools Pool opens on demand (Pool.Sizes). Only a test process given a
// connection budget holds them below what its roles and pool-size settings give (WithPoolBudget,
// ScaledPoolSizes), so that the Dispatch processes a test suite starts fit a test server too small
// for production's. The health probe's pool and retirement allowance, the registry's pool, the
// HNSW freeze's direct connection and the listener connections are the same whatever the budget
// (unscaledConnections), so none of them is here.
type PoolLimits struct {
	Shared                int32
	Rooms                 int32
	RoomAppends           int32
	Leases                int32
	Outbox                int32
	Relay                 int32
	Compaction            int32
	TextTrees             int32
	Horizon               int32
	GitHubGraphQLBulk     int32
	GitHubGraphQLTargeted int32
}

// productionPoolSizes is every pool at its default for all roles: what Open gives a process
// running all roles with no pool-size setting, and the sizes ScaledPoolSizes scales down from.
var productionPoolSizes = PoolLimits{
	Shared: sharedPoolSize, Rooms: RoomsPoolSize, RoomAppends: roomAppendsPoolSize, Leases: LeasePoolSize,
	Outbox: outboxPoolSize, Relay: relayPoolSize, Compaction: compactionPoolSize, TextTrees: textTreePoolSize,
	Horizon:           horizonPoolSize,
	GitHubGraphQLBulk: githubGraphQLLanePoolSize, GitHubGraphQLTargeted: githubGraphQLLanePoolSize,
}

// minimumPoolSizes is the smallest size at which each pool still serves every caller without a
// deadlock, the floor ScaledPoolSizes keeps it at:
//
//   - Shared, 2: a caller that holds a connection asks for no second one on the same context
//     (poolguard.ErrNestedAcquire), except the decisions step, which holds one for its session lock while
//     its pass's statements and transactions take another, one at a time (docs.DecisionStep,
//     acquireStepConn), and the two index builds, the search index build and the meaning-vector
//     index build (BuildMeaningVectorIndexes), whose lock watch reads on a second while their
//     builds run on the first. The watch runs independently while a build's statement runs, and a
//     holder's diagnosis after a timed-out wait acquires the second only within a bound
//     (searchIndexWatchConn, which both builds use), so two connections serve every caller.
//   - Rooms, 1: a load takes no lock and always finishes (RoomsPoolSize).
//   - RoomAppends, 1: a batch takes no other connection, and no holder of a document's lock waits
//     for one of these (roomAppendsPoolSize).
//   - Leases, 4: an intake's take-over holds its consumer lease's connection while its SetToken
//     takes a second (LeasePoolSize), and the three intakes - the two delivery intakes and the
//     Legion state intake, which runs with or without the GitHub App - take their durables over
//     independently, so three connections can be held while all three take-overs wait for a
//     fourth. Every other caller, the CI intake's hold among them, holds one at a time.
//   - Outbox, 1: the scan and the hold's renewal take turns. Production's second connection is
//     what keeps a renewal from waiting behind a batch's statement (outboxPoolSize).
//   - Relay, 1: a relay holds one connection at a time, for one statement or one short
//     transaction, so the relays in flight take turns on one (relayPoolSize).
//   - Compaction, 1: one serves one compaction (compactionPoolSize).
//   - TextTrees, 1: the fill never asks for a second connection while it holds one (Pool.TextTrees).
//   - Horizon, 1: the observations, marks and reads take turns on one connection. The observation
//     started in place of one its callers passed over waits there until the passed-over one's
//     statements end (horizonPoolSize): it is late, but no deadlock, since those statements ask
//     for no second connection and wait for no caller. Production's second connection is what lets
//     it start at once.
//   - GitHubGraphQLBulk and GitHubGraphQLTargeted, 1 each: a query takes one slot connection and
//     uses the separate shared request pool to check or record a GitHub cooldown.
var minimumPoolSizes = PoolLimits{Shared: 2, Rooms: 1, RoomAppends: 1, Leases: 4, Outbox: 1, Relay: 1, Compaction: 1, TextTrees: 1, Horizon: 1, GitHubGraphQLBulk: 1, GitHubGraphQLTargeted: 1}

const testHooksListenerConnections = 1

const ConnectionsPerTestProcess = ConnectionsPerProcess + testHooksListenerConnections

// unscaledConnections is what a process given a connection budget reserves outside PoolLimits,
// whatever its budget: the health probe's pool and retirement allowance, the registry's pool, the
// HNSW freeze's direct connection and one connection per listener it may hold at once, the test
// hooks' included.
const unscaledConnections = healthPoolSize + healthRetirementAllowance + registryPoolSize + ListenerConnections + testHooksListenerConnections + HNSWFreezeConnections

func MinBudget() int { return unscaledConnections + minimumPoolSizes.total() }

// ScaledPoolSizes is the pool sizes of a test process that may open budget connections to Postgres
// in all, the test hooks' listener among them. Every pool starts at its minimum
// (minimumPoolSizes); what the budget leaves beyond the minimums and the connections no budget
// scales (unscaledConnections) is shared among the pools in proportion to what each gives up from
// its production size, rounded down, and the connections the rounding leaves go one each to the
// pools it took most from, so the sizes use the whole budget. A budget that holds production's
// sizes gets exactly them. A budget below MinBudget is refused. Open holds each pool to the lesser
// of this size and the one its roles and pool-size settings give (effectivePoolSizes.within), so a
// budget never opens a pool its roles do not open, and never grows one.
func ScaledPoolSizes(budget int) (PoolLimits, error) {
	least := MinBudget()
	if budget < least {
		return PoolLimits{}, fmt.Errorf("a budget of %d connections is below the %d one Dispatch process opens with every pool at its smallest (store.MinBudget)",
			budget, least)
	}
	givenUp := productionPoolSizes.total() - minimumPoolSizes.total()
	spare := budget - least
	if spare >= givenUp {
		return productionPoolSizes, nil
	}
	sizes := minimumPoolSizes
	scaled, production := sizes.fields(), productionPoolSizes.fields()
	handed := 0
	remainders := make([]int, len(scaled))
	for i, size := range scaled {
		share := spare * int(*production[i]-*size)
		*size += int32(share / givenUp)
		handed += share / givenUp
		remainders[i] = share % givenUp
	}
	order := make([]int, len(scaled))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return remainders[b] - remainders[a] })
	for _, i := range order[:spare-handed] {
		*scaled[i]++
	}
	return sizes, nil
}

// limitKinds is the row of the pool table of each size fields gives, in the same order.
var limitKinds = [...]poolKind{sharedPool, roomsPool, roomAppendsPool, leasesPool, outboxPool, relayPool, compactionPool, textTreesPool, horizonPool, githubGraphQLBulkPool, githubGraphQLTargetedPool}

// fields is every size in s, in the order PoolLimits declares them.
func (s *PoolLimits) fields() []*int32 {
	return []*int32{&s.Shared, &s.Rooms, &s.RoomAppends, &s.Leases, &s.Outbox, &s.Relay, &s.Compaction, &s.TextTrees, &s.Horizon, &s.GitHubGraphQLBulk, &s.GitHubGraphQLTargeted}
}

// total is the connections the pools of s may hold together.
func (s PoolLimits) total() int {
	total := 0
	for _, size := range s.fields() {
		total += int(*size)
	}
	return total
}

func (s effectivePoolSizes) limits() PoolLimits {
	var limits PoolLimits
	for i, size := range limits.fields() {
		*size = int32(s[limitKinds[i]])
	}
	return limits
}

func (s effectivePoolSizes) within(budget PoolLimits) effectivePoolSizes {
	for i, limit := range budget.fields() {
		kind := limitKinds[i]
		s[kind] = min(s[kind], int(*limit))
	}
	return s
}

// Outbox is the pool the events outbox reads and records events through, reads the
// followers and authors a publish routes to, and holds its publisher hold on. Under load the API's
// requests queue for the shared pool's connections, and an outbox statement queued behind them
// holds back every event behind it, or lets the hold lapse; on a pool of its own it waits for none
// of them, and holds no connection a request could use.
func (p *Pool) Outbox() (*Pool, error) {
	opened, err := p.separate(&p.outbox, outboxPool, nil)
	if err != nil {
		return nil, err
	}
	return p.wrapSeparate(opened), nil
}

const relayPoolSize = 4

const relayApplicationName = "dispatch-relay"

// OpenRelay opens the delivery relay's pool, at Sizes().Relay connections, every one of them
// opened at once (MinConns at the pool's size), and is a no-op once it is open. The boot opens
// it before it builds the outbox (cmd/dispatch), rather than leaving it to the first relay,
// because a pool that builds a connection on demand makes the first relay of a burst wait for that
// build - the 50 ms of a dial here, and far longer where the burst is itself what the dials queue
// behind. A failure to open it fails the boot, as the outbox pool's does.
//
// It refuses from the moment Close begins, as separate does: a pool opened after Close would be
// one nobody closes. It refuses a process whose roles do not open the relay's pool
// (ErrPoolOutsideRoles), as every separate pool does.
func (p *Pool) OpenRelay() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	if p.relay.Load() != nil {
		return nil
	}
	row := poolTable[relayPool]
	if err := row.checkRoles(p.roles); err != nil {
		return err
	}
	var opened *pgxpool.Pool
	if _, err := p.openSeparateLocked(&opened, p.poolSizes[relayPool], row.Name, row.applicationName, nil, func(config *pgxpool.Config) {
		config.MinConns = config.MaxConns
	}); err != nil {
		return err
	}
	p.relay.Store(opened)
	return nil
}

type relayPoolKey struct{}

func OnRelayPool(ctx context.Context) context.Context {
	return context.WithValue(ctx, relayPoolKey{}, true)
}

func (p *Pool) pgxFor(ctx context.Context) *pgxpool.Pool {
	if marked, _ := ctx.Value(relayPoolKey{}).(bool); marked {
		if relay := p.relay.Load(); relay != nil {
			return relay
		}
	}
	return p.pool
}

const compactionPoolSize = 2

func (p *Pool) Compaction() (*pgxpool.Pool, error) {
	return p.separate(&p.compaction, compactionPool, nil)
}

const compactionApplicationName = "dispatch-compaction"

const textTreePoolSize = 2

const TextTreeStatementTimeout = time.Minute

var textTreeSessionSettings = map[string]string{
	"statement_timeout": strconv.FormatInt(StatementTimeout(TextTreeStatementTimeout).Milliseconds(), 10),
}

func (p *Pool) TextTrees() (*Pool, error) {
	opened, err := p.separate(&p.textTrees, textTreesPool, textTreeSessionSettings)
	if err != nil {
		return nil, err
	}
	// The pool this wraps is the same database's, so it shares the set of versions known to have
	// a partition of text_trees.
	wrapped := p.wrapSeparate(opened)
	wrapped.ensuredTextTreeVersions = p.textTreeVersions()
	return wrapped, nil
}

const horizonPoolSize = 2

func (p *Pool) Horizon() (*pgxpool.Pool, error) {
	return p.separate(&p.horizon, horizonPool, nil)
}

func (p *Pool) wrapSeparate(pool *pgxpool.Pool) *Pool {
	return &Pool{pool: pool, roles: p.roles, poolSizes: p.poolSizes, baseAppName: p.baseAppName}
}

func (p *Pool) githubGraphQLPool(bulk bool) (*pgxpool.Pool, error) {
	if bulk {
		return p.separate(&p.githubGraphQLBulk, githubGraphQLBulkPool, nil)
	}
	return p.separate(&p.githubGraphQLTargeted, githubGraphQLTargetedPool, nil)
}

const (
	graphQLTargetedLane = iota
	graphQLBulkLane
)

var graphQLLaneNames = [...]string{"targeted", "bulk"}

func (p *Pool) RegisterGitHubGraphQLMetrics(registry *metrics.Registry) {
	waits := registry.NewCounter("envoy_dispatch_github_graphql_pool_waits_total",
		"GraphQL requests that found all connections in their lane checked out before acquisition.")
	for _, name := range graphQLLaneNames {
		waits.Add(0, [2]string{"lane", name})
	}
	p.mu.Lock()
	p.githubGraphQLWaits = waits
	p.mu.Unlock()
}

func (p *Pool) noteGraphQLPoolWait(ctx context.Context, lane int, installation int64) {
	p.mu.Lock()
	holders, waits := p.githubGraphQLHolders[lane], p.githubGraphQLWaits
	p.mu.Unlock()
	name := graphQLLaneNames[lane]
	if waits != nil {
		waits.Inc([2]string{"lane", name})
	}
	active := slices.DeleteFunc(holders[:], func(id int64) bool { return id == 0 })
	slog.WarnContext(ctx, "dispatch: GitHub GraphQL lane is full", "lane", name, "installation", installation, "holding_installations", active)
}

func (p *Pool) trackGraphQLConnection(lane int, installation int64) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	index := slices.Index(p.githubGraphQLHolders[lane][:], 0)
	p.githubGraphQLHolders[lane][index] = installation
	return index
}

func (p *Pool) forgetGraphQLConnection(lane, index int) {
	p.mu.Lock()
	p.githubGraphQLHolders[lane][index] = 0
	p.mu.Unlock()
}

type graphQLSlotKey struct {
	installation int64
	bulk         bool
}

func (p *Pool) graphQLLocalSlot(key graphQLSlotKey) chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	slot := p.githubGraphQLSlots[key]
	if slot == nil {
		if p.githubGraphQLSlots == nil {
			p.githubGraphQLSlots = make(map[graphQLSlotKey]chan struct{})
		}
		slot = make(chan struct{}, 1)
		p.githubGraphQLSlots[key] = slot
	}
	return slot
}

const graphQLSlotSQLKey = `hashtextextended('dispatch/github/graphql:' || $1::bigint::text || ':' || $2::boolean::text, 0)`

func (p *Pool) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (release func(), err error) {
	local := p.graphQLLocalSlot(graphQLSlotKey{installation, bulk})
	select {
	case local <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() {
		if release == nil {
			<-local
		}
	}()
	pool, err := p.githubGraphQLPool(bulk)
	if err != nil {
		return nil, err
	}
	lane := graphQLTargetedLane
	if bulk {
		lane = graphQLBulkLane
	}
	if stats := pool.Stat(); stats.AcquiredConns() >= stats.MaxConns() {
		p.noteGraphQLPoolWait(ctx, lane, installation)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	index := p.trackGraphQLConnection(lane, installation)
	if err := ExecLockWait(ctx, conn, `select pg_advisory_lock(`+graphQLSlotSQLKey+`)`, installation, bulk); err != nil {
		cleanup, cancel := duty.LeaseCall()
		defer cancel()
		p.forgetGraphQLConnection(lane, index)
		return nil, errors.Join(err, conn.Hijack().Close(cleanup))
	}
	return func() {
		defer func() { <-local }()
		p.forgetGraphQLConnection(lane, index)
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock(`+graphQLSlotSQLKey+`)`, installation, bulk); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
			slog.Warn("dispatch: release the GitHub GraphQL slot", "installation", installation, "bulk", bulk, "error", err)
		}
	}, nil
}

// separate opens the pool held at field on demand (openSeparateLocked) and closes it with the
// shared pool. It refuses from the moment Close begins (ErrPoolClosed). Each caller holds mu for
// the whole check-and-open so two of them cannot open two pools, and one opened after Close would
// be a pool nobody closes.
func (p *Pool) separate(field **pgxpool.Pool, kind poolKind, settings map[string]string) (*pgxpool.Pool, error) {
	return p.openSeparate(field, poolTable[kind], p.poolSizes[kind], settings)
}

func (p *Pool) listenerPool() (*pgxpool.Pool, error) {
	return p.openSeparate(&p.listen, PoolRow{Name: "listener", Roles: roles.All}, listenerPoolSize, nil)
}

func (p *Pool) openSeparate(field **pgxpool.Pool, row PoolRow, size int, settings map[string]string) (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.openSeparateForRoleLocked(field, row, size, settings)
}

func (p *Pool) openSeparateForRoleLocked(field **pgxpool.Pool, row PoolRow, size int, settings map[string]string) (*pgxpool.Pool, error) {
	if p.closed {
		return nil, ErrPoolClosed
	}
	if err := row.checkRoles(p.roles); err != nil {
		return nil, err
	}
	return p.openSeparateLocked(field, size, row.Name, row.applicationName, settings)
}

func (p *Pool) healthPool() (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.healthClosed {
		return nil, ErrPoolClosed
	}
	row := poolTable[healthPool]
	if err := row.checkRoles(p.roles); err != nil {
		return nil, err
	}
	return p.openSeparateLocked(&p.health, row.Default, row.Name, row.applicationName, nil, func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	})
}

// openSeparateLocked is the pool held at field, opened when there is none from separateConfig,
// which each configure function then adjusts before the pool opens. Its caller holds mu and has
// checked the pool's roles and close state.
func (p *Pool) openSeparateLocked(field **pgxpool.Pool, size int, name, applicationName string, settings map[string]string, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	if *field != nil {
		return *field, nil
	}
	config := p.separateConfig(size, applicationName, settings)
	for _, fn := range configure {
		fn(config)
	}
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open %s pool: %w", name, err)
	}
	*field = opened
	return opened, nil
}

// RegistryConfig prepares the fixed-size pool processes.Register owns.
func (p *Pool) RegistryConfig() (*pgxpool.Config, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	row := poolTable[registryPool]
	if err := row.checkRoles(p.roles); err != nil {
		return nil, err
	}
	return p.separateConfig(row.Default, row.applicationName, nil), nil
}

func (p *Pool) applicationName(name string) string {
	if p.baseAppName == "" {
		return name
	}
	return p.baseAppName + "/" + name
}

// separateConfig is a pool configuration copied from the shared pool's and sized at size. Its
// connections name themselves applicationName in pg_stat_activity, after the shared pool's own name
// when it has one (applicationName), or keep the shared pool's name when it is empty, and send
// settings in their startup message beside the shared pool's (sessionSettings). The copy keeps the
// shared pool's tracer, so its connections give back a large statement's arguments on release too
// (argumentReleaser), and keeps any MaxConnIdleTime and HealthCheckPeriod configured on the shared
// pool (WithMaxConnIdleTime).
func (p *Pool) separateConfig(size int, applicationName string, settings map[string]string) *pgxpool.Config {
	config := p.pool.Config()
	config.MaxConns = int32(size)
	// Both minimums, not just MinConns: a floor inherited from the shared pool's DSN would be
	// a target these pools cannot reach - pool_min_idle_conns=2 on a one-connection health
	// pool - which pgxpool re-attempts, and puddle refuses as full, every health-check period.
	config.MinConns = 0
	config.MinIdleConns = 0
	if applicationName != "" || len(settings) > 0 {
		if config.ConnConfig.RuntimeParams == nil {
			config.ConnConfig.RuntimeParams = make(map[string]string)
		}
		maps.Copy(config.ConnConfig.RuntimeParams, settings)
		if applicationName != "" {
			config.ConnConfig.RuntimeParams["application_name"] = p.applicationName(applicationName)
		}
	}
	return config
}

// ArmLeaseExit gives serving shutdown's deadline to Close. It bounds only Close's wait for
// cancelled callbacks still running under duty.Exclusive, not its wait for database statements.
func (p *Pool) ArmLeaseExit(deadline time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leaseExit = deadline
}

func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if p.leaseCallers != nil {
		p.leaseCallers.pool.opened.Store(nil)
	}
	p.closed = true
	separates := []*pgxpool.Pool{p.rooms, p.roomAppends, p.listen, p.leases, p.outbox, p.relay.Load(), p.compaction, p.textTrees, p.horizon, p.githubGraphQLBulk, p.githubGraphQLTargeted}
	leaseCallers, leaseExit := p.leaseCallers, p.leaseExit
	p.leaseCallers = nil
	p.mu.Unlock()
	if leaseCallers != nil && !leaseExit.IsZero() {
		timer := time.AfterFunc(time.Until(leaseExit), leaseCallers.pool.detachStoppedPasses)
		defer timer.Stop()
	}
	for _, separate := range separates {
		if separate != nil {
			separate.Close()
		}
	}
	p.pool.Close()
	p.mu.Lock()
	p.healthClosed = true
	health := p.health
	p.mu.Unlock()
	if health != nil {
		health.Close()
	}
	p.healthRetirementsDone.Wait()
}

func (p *Pool) Config() *pgxpool.Config { return p.pool.Config() }

func (p *Pool) Stat() *pgxpool.Stat { return p.pool.Stat() }

// PoolStats is one open pool's connection counts.
type PoolStats struct {
	Name string
	Stat *pgxpool.Stat
}

// Stats reports the shared pool's and every opened separate pool's connection counts, in one fixed
// order. An unopened separate pool is omitted and never opened by reading Stats, so scraping it
// opens no connection.
func (p *Pool) Stats() []PoolStats {
	p.mu.Lock()
	entries := [...]struct {
		name string
		pool *pgxpool.Pool
	}{
		{"requests", p.pool},
		{"rooms", p.rooms},
		{"room-appends", p.roomAppends},
		{"health", p.health},
		{"listen", p.listen},
		{"leases", p.leases},
		{"outbox", p.outbox},
		{"relay", p.relay.Load()},
		{"compaction", p.compaction},
		{"horizon", p.horizon},
		{"text-trees", p.textTrees},
		{"github-graphql-bulk", p.githubGraphQLBulk},
		{"github-graphql-targeted", p.githubGraphQLTargeted},
	}
	p.mu.Unlock()

	stats := make([]PoolStats, 0, len(entries))
	for _, entry := range entries {
		if entry.pool == nil {
			continue
		}
		stats = append(stats, PoolStats{Name: entry.name, Stat: entry.pool.Stat()})
	}
	return stats
}

type ConnectionUse struct {
	InUse    int32
	Returned int64
}

func (p *Pool) Use() ConnectionUse {
	p.mu.Lock()
	rooms, roomAppends := p.rooms, p.roomAppends
	p.mu.Unlock()
	var use ConnectionUse
	for _, pool := range []*pgxpool.Pool{p.pool, rooms, roomAppends} {
		if pool == nil {
			continue
		}
		stat := pool.Stat()
		use.InUse += stat.AcquiredConns()
		use.Returned += stat.AcquireCount() - int64(stat.AcquiredConns())
	}
	return use
}

func (p *Pool) RoomPoolStats() (rooms, roomAppends *pgxpool.Stat) {
	p.mu.Lock()
	roomsPool, appendsPool := p.rooms, p.roomAppends
	p.mu.Unlock()
	if roomsPool != nil {
		rooms = roomsPool.Stat()
	}
	if appendsPool != nil {
		roomAppends = appendsPool.Stat()
	}
	return rooms, roomAppends
}

func (p *Pool) guard(ctx context.Context) error {
	if err := poolguard.Check(ctx); err != nil {
		logRefusal()
		return err
	}
	return nil
}

func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.queryAtCut(ctx, cut, sql, args)
	}
	rows, err := p.pgxFor(ctx).Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if !poolguard.Tracked(ctx) {
		return rows, nil
	}
	release := poolguard.Hold(ctx)
	return &trackedRows{Rows: rows, release: release}, nil
}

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

func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := p.guard(ctx); err != nil {
		return errRow{err: err}
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.queryRowAtCut(ctx, cut, sql, args)
	}
	return p.pgxFor(ctx).QueryRow(ctx, sql, args...)
}

func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := p.guard(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.execAtCut(ctx, cut, sql, args)
	}
	return p.pgxFor(ctx).Exec(ctx, sql, args...)
}

func (p *Pool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if err := refuseAtCut(ctx, "Acquire"); err != nil {
		return nil, err
	}
	return p.pgxFor(ctx).Acquire(ctx)
}

func (p *Pool) AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error {
	if err := p.guard(ctx); err != nil {
		return err
	}
	if err := refuseAtCut(ctx, "AcquireFunc"); err != nil {
		return err
	}
	return p.pgxFor(ctx).AcquireFunc(ctx, fn)
}

func (p *Pool) AcquireAllIdle(ctx context.Context) []*pgxpool.Conn {
	if err := p.guard(ctx); err != nil {
		return nil
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		return nil
	}
	return p.pool.AcquireAllIdle(ctx)
}

func (p *Pool) CopyFrom(
	ctx context.Context,
	table pgx.Identifier,
	columns []string,
	source pgx.CopyFromSource,
) (int64, error) {
	if err := p.guard(ctx); err != nil {
		return 0, err
	}
	if err := refuseAtCut(ctx, "CopyFrom"); err != nil {
		return 0, err
	}
	return p.pgxFor(ctx).CopyFrom(ctx, table, columns, source)
}

func (p *Pool) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := p.guard(ctx); err != nil {
		return errBatchResults{err: err}
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.sendBatchAtCut(ctx, cut, batch)
	}
	return p.pgxFor(ctx).SendBatch(ctx, batch)
}

func QueueExec(b *pgx.Batch, what, sql string, args ...any) {
	b.Queue(sql, args...).Fn = func(results pgx.BatchResults) error {
		if _, err := results.Exec(); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}
}

func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.begin(ctx, pgx.TxOptions{})
}

func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.begin(ctx, options)
}

func (p *Pool) begin(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	cut, atCut := asof.CutFrom(ctx)
	if atCut {
		if options.BeginQuery != "" {
			return nil, &RefusedAtCutError{Method: "BeginTx with BeginQuery", Cut: cut}
		}
		options.AccessMode = pgx.ReadOnly
	}
	tx, err := p.pgxFor(ctx).BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	beforeCommit := beforeCommitOf(ctx)
	if poolguard.Tracked(ctx) || beforeCommit != nil {
		tx = &trackedTx{Tx: tx, release: poolguard.Hold(ctx), beforeCommit: beforeCommit}
	}
	if atCut {
		tx = &cutTx{Tx: tx, cut: cut}
	}
	return tx, nil
}

type BeforeCommit func(ctx context.Context, tx pgx.Tx) error

// BeforeCommitError is the failure of a transaction's BeforeCommit step: the transaction rolled
// back and its COMMIT was never sent, so nothing it wrote is stored. Err is the step's own failure,
// which errors.Is and errors.As reach and whose message it keeps. A caller that must tell a write
// that may have landed from one that did not reads it: a step the caller's deadline ended is
// still a COMMIT that never ran, though pgx reports the step's statement as sent.
type BeforeCommitError struct {
	Err error
}

func (e *BeforeCommitError) Error() string { return e.Err.Error() }

func (e *BeforeCommitError) Unwrap() error { return e.Err }

type beforeCommitKey struct{}
type beforeRequestWriteCommitKey struct{}

func beforeCommitOf(ctx context.Context) BeforeCommit {
	ordinary, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	requestWrite, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return chainBeforeCommit(requestWrite, ordinary)
}

func chainBeforeCommit(first, then BeforeCommit) BeforeCommit {
	if first == nil {
		return then
	}
	if then == nil {
		return first
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := first(ctx, tx); err != nil {
			return err
		}
		return then(ctx, tx)
	}
}

func WithBeforeRequestWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, chainBeforeCommit(earlier, step))
}

func WithoutRequestWriteCommit(ctx context.Context) context.Context {
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, BeforeCommit(nil))
}

func WithBeforeCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	step = chainBeforeCommit(earlier, step)
	return context.WithValue(ctx, beforeCommitKey{}, step)
}

func WithoutBeforeCommit(ctx context.Context) context.Context {
	return context.WithValue(WithoutRequestWriteCommit(ctx), beforeCommitKey{}, BeforeCommit(nil))
}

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

func (t *trackedTx) end() {
	if t.release != nil {
		t.release()
	}
}

type errRow struct {
	err error
}

func (r errRow) Scan(...any) error { return r.err }

type errBatchResults struct {
	err error
}

func (b errBatchResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, b.err }
func (b errBatchResults) Query() (pgx.Rows, error)         { return nil, b.err }
func (b errBatchResults) QueryRow() pgx.Row                { return errRow{err: b.err} }
func (b errBatchResults) Close() error                     { return b.err }
func (b errBatchResults) Tx() pgx.Tx                       { return nil }
