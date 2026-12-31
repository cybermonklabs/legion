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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/metrics"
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

// Pool is a Dispatch system or request pool. It refuses a second pooled connection while the
// caller holds one (poolguard.ErrNestedAcquire). Request pools require viewer state and never
// hand out raw connections or separate pools.
//
// The pool sends each statement through its Conn: the pgx pools it holds, under each decorator it
// was opened with (WithDecorator). A decorator may bind a statement, refuse it or refuse a
// connection the pool would hand out (Conn.CheckContext); with none, each statement goes as the
// caller wrote it. The pools that Outbox and TextTrees hand out, and the delivery relay's
// (OnRelayPool), send through the same decorators. Every other pool beside the shared one hands out
// pgx connections no decorator sees, so it asks CheckContext at each acquire and gives none under a
// context a decorator refuses (refusePrepared). The nested-acquire guard runs before the Conn.
type Pool struct {
	pool        *pgxpool.Pool
	request     *requestPart
	conn        Conn
	decorators  []Decorator
	batchTracer pgx.BatchTracer
	roles       roles.Set
	poolSizes   effectivePoolSizes
	baseAppName string
	turns       *turnQueue
	// onPgError is the shared pool's handler of a Postgres error before WithIdleSessionEnded's report, which names the pool,
	// so that each separate pool reports under its own name (ConfigNamed).
	onPgError        pgconn.PgErrorHandler
	idleSessionEnded func(EndedSession)
	cancels          *poolCancels
	mu               sync.Mutex
	rooms            *pgxpool.Pool
	documentChecks   *pgxpool.Pool
	roomAppends      *pgxpool.Pool
	health           *pgxpool.Pool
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
	eventWakes            *pgxpool.Pool
	indexBuilds           *pgxpool.Pool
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
	requests                []*Pool
	// closed refuses every separate pool but the health probe's from the moment Close begins
	// (separate); healthClosed refuses that one too, once Close has closed every other pool
	// (healthPool).
	closed            bool
	healthClosed      bool
	repeatBacklog     atomic.Int64
	repeatBacklogRead atomic.Bool
}

// Conn is what a Pool sends its statements through. BeginTx tracks the transaction it opens
// (trackedTx), so a decorator that wraps the transaction wraps it outside the tracking. BeginRead
// opens a read-only transaction on the pgx pool the Pool wraps, never the delivery relay's, that
// marks no hold and takes no BeforeCommit step. On a request pool the transaction carries the
// reader and the role that its context names, and the server's own work opens it on the system pool.
// PlanTxStatement takes a transaction of this pool, so a decorator that binds the text of a
// transaction's statements binds its text too.
// CheckContext refuses method, by which the pool is about to hand out a connection that sends
// what its holder writes, under a context the decorator does not let such a connection serve.
type Conn interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
	SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
	SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults
	SendTxBatchUnnamed(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults
	PlanTxStatement(ctx context.Context, tx pgx.Tx, bound time.Duration, sql string, args []any, open ...int) (*PlannedStatement, error)
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
	BeginRead(ctx context.Context) (pgx.Tx, error)
	CheckContext(ctx context.Context, method string) error
}

// Decorator wraps a Conn, and passes each call on to it, changes it or refuses it.
type Decorator func(Conn) Conn

// NewPool wraps an open pgx pool with all roles, whose separate pools open at the default sizes,
// under decorators, the last of which sees each call first.
func NewPool(pool *pgxpool.Pool, decorators ...Decorator) *Pool {
	wrapped := &Pool{pool: pool, roles: roles.All, poolSizes: PoolSizes{}.effective(roles.All)}
	if pool != nil {
		wrapped.baseAppName = pool.Config().ConnConfig.RuntimeParams["application_name"]
	}
	return wrapped.under(decorators)
}

func (p *Pool) under(decorators []Decorator) *Pool {
	if p.pool != nil {
		p.batchTracer, _ = p.pool.Config().ConnConfig.Tracer.(pgx.BatchTracer)
	}
	p.decorators, p.conn = decorators, baseConn{p}
	if p.turns == nil {
		p.turns = newTurnQueue(defaultTurnLimits)
		if p.pool != nil {
			p.turns.limits = turnLimitsOf(p.pool.Config().MaxConns)
		}
	}
	for _, decorate := range decorators {
		p.conn = decorate(p.conn)
	}
	return p
}

type baseConn struct{ p *Pool }

func (c baseConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	target, settings, err := c.p.routeStatement(ctx, sql)
	if err != nil {
		return nil, err
	}
	if settings != nil {
		return target.queryViewed(ctx, settings, sql, args)
	}
	return target.pgxFor(ctx).Query(ctx, sql, args...)
}

func (c baseConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	target, settings, err := c.p.routeStatement(ctx, sql)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	if settings != nil {
		return target.queryRowViewed(ctx, settings, sql, args)
	}
	return target.pgxFor(ctx).QueryRow(ctx, sql, args...)
}

func (c baseConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	target, settings, err := c.p.routeStatement(ctx, sql)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if settings != nil {
		return target.execViewed(ctx, settings, sql, args)
	}
	return target.pgxFor(ctx).Exec(ctx, sql, args...)
}

func (c baseConn) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	target, settings, err := c.p.route(ctx)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	if settings == nil {
		return target.pgxFor(ctx).SendBatch(ctx, batch)
	}
	if err := requireBatchRules(ctx, batch); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	return target.sendBatchViewed(ctx, settings, batch)
}

func (c baseConn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return c.p.beginRouted(ctx, options)
}

func (c baseConn) BeginRead(ctx context.Context) (pgx.Tx, error) {
	target, settings, err := c.p.route(ctx)
	if err != nil {
		return nil, err
	}
	options := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	tx, err := beginStatement(ctx, target.pool, options, settings, beginSQL(options))
	if err != nil || settings == nil {
		return tx, err
	}
	return &requestTx{Tx: tx}, nil
}

func (c baseConn) CheckContext(_ context.Context, method string) error {
	return c.p.refuseOnRequest(method)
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
// the DSN another repository's URL builder writes. The default is 48: 64, less the delivery
// relay's pool, the document checks' pool, the GitHub GraphQL lanes' connections and the health
// retirement allowance, so that ConnectionsPerProcess holds them without growing for them. Where
// the roles include worker, the setting also counts the background index builds' own pool
// (IndexBuildConnections), for the same reason, so the shared pool there is the setting less
// those, 42 at the default (PoolRow.indexBuildsShare). A request takes a connection for each
// statement in turn. At about 240 agent requests a minute, a pool of sixteen runs out of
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
const sharedPoolSize = 64 - healthRetirementAllowance - relayPoolSize - DocumentChecksPoolSize - 2*githubGraphQLLanePoolSize

const workerSharedPoolSize = sharedPoolSize - IndexBuildConnections

// defaultSystemPoolSize is what divideShared leaves the owner's pool of a shared pool of
// sharedPoolSize, for what runs as the tables' owner: the background loops, the document service and
// the grant read of each request's caller. A process of every role divides workerSharedPoolSize in
// the same proportion, since its background index builds have a pool of their own.
const defaultSystemPoolSize = 13

// sharedPartFloor is the fewest connections of each part of a shared pool of at least twice as many.
const sharedPartFloor = 2

// divideShared divides the shared pool of a process that runs set into the request pool and the
// system pool. A process that serves no caller keeps the request pool at its floor: it does its own
// work on the system pool, and a statement that reaches its request pool still runs under row
// security. Other processes divide any size as they divide the default.
func divideShared(set roles.Set, shared int) (request, system int) {
	if !set.Has(roles.API) && !set.Has(roles.Rooms) {
		return sharedPartFloor, shared - sharedPartFloor
	}
	system = max(sharedPartFloor, shared*defaultSystemPoolSize/sharedPoolSize)
	return shared - system, system
}

// SharedParts is how many connections of p's shared pool a request pool and the owner's pool beside
// it would each take. Open does not divide the shared pool: it gives the owner's pool the whole size.
func (p *Pool) SharedParts() (request, system int) {
	return divideShared(p.roles, p.poolSizes[sharedPool])
}

// SharedPartsFor is SharedParts of a process that runs set with the pool sizes sizes.
func SharedPartsFor(set roles.Set, sizes PoolSizes) (request, system int) {
	return divideShared(set, sizes.effective(set)[sharedPool])
}

// Dispatch's github_rate_reading logs show three active installations of its GitHub App.
// Each lane reserves a connection for each of those installations, plus one spare, from the
// existing shared budget. Local waiters for the same installation use no connection.
const githubGraphQLLanePoolSize = 4

// RoomsPoolSize bounds the connections document loads use. Loading takes no lock and always
// finishes, so one is enough for the pool to be deadlock-free; a few let cold rooms load
// concurrently. Measured on the real server, eight cold rooms loading at once are no faster at
// eight connections than at one, so this is small on purpose.
const RoomsPoolSize = 4

// roomsApplicationName is how a connection of the rooms pool (Pool.Rooms) names itself in
// pg_stat_activity, so a reader of the database's sessions can tell a document load from a request.
const roomsApplicationName = "dispatch-rooms"

// DocumentChecksPoolSize bounds the connections on which a read of a document asks for the
// document's stored head or stamp, and fetches the rows an open room lacks (Pool.DocumentChecks).
// A load of a document can hold a connection for as long as it folds, so no load uses this pool,
// and a short read never waits behind one.
//
// It cannot deadlock. Whoever holds one of these connections runs one statement, or one read-only
// transaction of one batch (docs.PgVersioned.DocumentStamps), waits for no lock and takes no other
// connection. The holder decodes nothing: the rows are decoded once the connection is back. Most
// statements send a few bytes or the newest rows. Where an edit still waits for a missing one, a
// fetch also sends the older rows that hold it, and after a compaction one such row is the whole
// document.
const DocumentChecksPoolSize = 3

const documentChecksApplicationName = "dispatch-document-checks"

// roomAppendsPoolSize bounds the connections the document rooms' browser updates are stored on
// (Pool.RoomAppends). The docs package's appendRoomTx takes one for each transaction it runs, a
// room's batch of browser updates and the append of its parked bytes among them, and a room's load
// can open one ahead of its first batch (warmRoomAppends). A room's queued browser updates are
// stored together, in one transaction, so a room holds a connection for its batch's few round
// trips, and a handful of connections serve many rooms writing at once. Eight is twice the rooms
// pool and an eighth of the shared one: every connection here is one more in the server's total
// against the database's limit, so it is small on purpose, and a room that finds all eight held
// waits until one is given back.
//
// It cannot deadlock. A batch holds its connection and the document's advisory lock and takes no
// other connection (poolguard.HoldsConnection stays on its context, so a read of the shared pool under
// it is refused), and no holder of a document lock ever waits for a connection of this pool:
// settlements, live writes and the other withRoomTx callers take theirs where they always have,
// so every holder of a lock a batch can wait on finishes without one of these connections.
const roomAppendsPoolSize = 8

// roomAppendsApplicationName is how a connection of the room-appends pool (Pool.RoomAppends) names
// itself in pg_stat_activity.
const roomAppendsApplicationName = "dispatch-room-appends"

// healthPoolSize bounds the connections the health probe uses. The probe answers one question -
// is Postgres reachable, and at which schema - and asks it on a connection nothing else can take,
// so one is not a ration but the whole design.
const healthPoolSize = 1

// healthRetirementAllowance is how many failed health connections may finish closing on Postgres
// outside the health pool while the pool opens a replacement on its one slot. A probe whose round
// trip fails closes the failed connection's underlying transport socket synchronously before
// releasing any pool permit, then detaches the connection when this slot is free so the next probe
// can dial at once rather than wait up to 15 s for pgconn's cancel/cleanup handshake. Closing the
// raw socket before Hijack keeps at most one active pooled health client socket (plus pgconn's
// transient cancel sockets, which do not take a max_connections backend slot), while the retiring
// server backend may still be exiting as the replacement connects; this allowance accounts for
// that one overlapping server backend inside ConnectionsPerProcess. releaseOrRetireHealthConn
// counts the retirements in flight against this allowance: at the allowance, a further failure
// falls back to ordinary pool release so the process never exceeds healthPoolSize +
// healthRetirementAllowance health backends.
const healthRetirementAllowance = 1

// healthApplicationName is how a connection of the health pool names itself in pg_stat_activity.
const healthApplicationName = "dispatch-health"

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

// Rooms is where a document load takes its connection. A load runs while the request that
// triggered it holds an open transaction on this pool - it happens when an anchored write
// stamps its mark in a room nobody has opened yet - and it is deliberately not part of that
// transaction, because the loaded room outlives the request and must not roll back with it. A
// second connection from the shared pool is exactly what deadlocks it (poolguard.ErrNestedAcquire), so
// the loads have their own, opened on demand and closed with this pool: one per store, not one
// per caller who wants to read a document.
func (p *Pool) Rooms() (*pgxpool.Pool, error) {
	return p.separate(&p.rooms, roomsPool, nil)
}

// DocumentChecks is where a read of a document asks for its stored head or stamp, and fetches the
// rows an open room lacks. DocumentChecksPoolSize says what a caller may do with a connection of it.
func (p *Pool) DocumentChecks() (*pgxpool.Pool, error) {
	return p.separate(&p.documentChecks, documentChecksPool, nil)
}

// RoomAppends is where a document room stores its browser updates: a batch of one room's queued
// updates takes a connection here, holds it and the document's advisory lock for one transaction,
// and gives it back (roomAppendsPoolSize says why that cannot deadlock). On a pool of their own
// the appends wait for no request and hold no connection a request could use, and a request
// waits for none of them.
func (p *Pool) RoomAppends() (*pgxpool.Pool, error) {
	return p.separate(&p.roomAppends, roomAppendsPool, nil, closeWhenContextEnds)
}

// Healthy reports the highest schema migration Postgres has applied, read within
// healthProbeTimeout on a connection of a pool nothing else uses; the read is the reachability
// probe too, so an error means the database did not answer. /healthz makes this read through
// HealthyOnBy on clock.Real, under the end its handler is given (the zero value, healthProbeTimeout,
// in a deployment), and it must never queue behind a writer: proving the shared pool has a free
// connection is the wrong question, because during a busy period it legitimately has none. Like
// the rooms pool this one is outside the nested-acquire guard, because a separate pool cannot
// close the cycle the guard prevents.
//
// The version is read from schema_migrations on every call rather than remembered from this
// process's own Migrate, so it reports what the database holds: a deploy check compares it with
// the highest migration in the commit the image was built from.
//
// It answers while Close waits for the connections still in use, so a caller waiting on Close
// (cmd/dispatch's shutdown) can tell a database still finishing work from one that has stopped
// answering; once Close has closed every other pool it closes this one and Healthy refuses
// (ErrPoolClosed).
func (p *Pool) Healthy(ctx context.Context) (int, error) {
	return p.HealthyOn(ctx, clock.Real())
}

// HealthyOn is Healthy with healthProbeTimeout armed on c, for a caller whose own waits run on a
// clock a test moves, such as a shutdown that counts failed probes toward its decision to exit
// and whose test ends each probe by moving a clocktest.Fake to the bound. The bound is the read's,
// armed on c alone with no wall-clock bound beneath it, so a read on a fake ends when the test
// moves the fake there and never because the test was slow to: on a fake, the read's context
// reports no deadline of its own (TestHealthyOnEndsItsProbeAtTheBoundArmedOnItsClock). It is not a
// cold dial's: pgxpool's two-minute ConnectTimeout bounds a dial on the wall clock
// (healthProbeTimeout). Healthy is HealthyOn on clock.Real, and a nil c is clock.Real.
func (p *Pool) HealthyOn(ctx context.Context, c clock.Clock) (int, error) {
	return p.HealthyOnBy(ctx, c, clock.Deadline{})
}

// HealthyOnBy is HealthyOn with its bound the end a test gave it (d, a clock.Deadline) in
// healthProbeTimeout's place, armed on c as d.WithTimeout arms it: the zero value keeps
// healthProbeTimeout, a moment bounds the read there on c, and no end arms nothing, so only the
// caller's context bounds the read. A deployment passes the zero value.
func (p *Pool) HealthyOnBy(ctx context.Context, c clock.Clock, d clock.Deadline) (int, error) {
	if c == nil {
		c = clock.Real()
	}
	health, err := p.healthPool()
	if err != nil {
		return 0, err
	}
	// Derived from the caller's context, as HealthyWithin's bound is.
	ctx, cancel := d.WithTimeout(c, ctx, healthProbeTimeout)
	defer cancel()
	return p.readSchemaVersion(ctx, health)
}

// HealthyWithin is Healthy with a bound the caller names, for the one caller whose read is not
// the serving process's: it reads the highest schema migration Postgres has applied, within
// bound, on a connection of a pool nothing else uses, and an error means the database did not
// answer. healthProbeTimeout is argued for a warm process - /healthz runs every few seconds on a
// connection this pool already holds open - and it must stay tight, because the probers that
// read a slow answer as a dead process are tighter still. The boot's first probe
// (cmd/dispatch/registry.go) is the opposite case: the health pool opens on its first read
// (healthPool), so that read always pays a fresh dial, and two seconds bounds the query where it
// has to bound the dial as well. A caller that is always cold names a bound that covers one.
func (p *Pool) HealthyWithin(ctx context.Context, bound time.Duration) (int, error) {
	health, err := p.healthPool()
	if err != nil {
		return 0, err
	}
	// Derived from the caller's context, so a request the client already gave up on ends with
	// it instead of holding the probe's one connection for the full bound.
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return p.readSchemaVersion(ctx, health)
}

// PingHealthWithin checks database reachability on the health pool without reading the schema.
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

// readSchemaVersion is the health probe's read on health, under the bound ctx carries: the highest
// schema migration Postgres has applied.
func (p *Pool) readSchemaVersion(ctx context.Context, health *pgxpool.Pool) (int, error) {
	// The cast holds the result at bigint whichever type the column has: a connection that
	// prepared this read while schema_migrations.version was an integer would otherwise fail it
	// once after a boot widens the column ("cached plan must not change result type").
	var version int
	err := p.runHealthProbe(ctx, health, func(ctx context.Context, conn *pgxpool.Conn) error {
		return conn.QueryRow(ctx, "select coalesce(max(version), 0)::bigint from schema_migrations").Scan(&version)
	})
	if err != nil {
		return 0, err
	}
	return version, nil
}

// runHealthProbe executes probe on an explicitly acquired connection of the health pool.
//
// Because the health pool disables pgxpool's acquire-time ping (healthPool), a reused idle
// connection that the server side already ended fails the probe's own statement rather than
// Acquire: a socket that closed answers with a connection error, and a backend the server ended
// while the connection sat idle (pg_terminate_backend, idle_session_timeout) answers with a FATAL
// ErrorResponse (57P01, 57P05), which pgconn returns as a *pgconn.PgError after closing the
// connection. When the first attempt fails while ctx is still live and the connection is now
// closed, whatever the error, runHealthProbe retires that connection and retries once on a fresh
// connection within the same ctx. An error that leaves the connection open, such as a non-FATAL
// PgError (42P01, an undefined table), never retries, and neither does a probe whose context has
// ended.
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

// releaseOrRetireHealthConn returns a healthy connection to the health pool and retires a closed,
// busy or non-idle one. On every retirement path (both Hijack and fallback Release) it closes the
// underlying transport socket synchronously before releasing any pool permit, so no replacement
// dial overlaps the failed client socket and TLS close_notify cannot stall the probe. While fewer
// than healthRetirementAllowance retirements are in flight, it counts this one
// (healthRetirements) and adds it to healthRetirementsDone under mu before Hijack frees the
// permit, so Pool.Close always observes and joins the retirement; at the allowance it falls back
// to ordinary Release so pgxpool holds the single pool permit until destruction completes and
// owns BeforeClose on that connection.
func (p *Pool) releaseOrRetireHealthConn(health *pgxpool.Pool, conn *pgxpool.Conn) {
	pgxConn := conn.Conn()
	pgConn := pgxConn.PgConn()
	if !pgxConn.IsClosed() && !pgConn.IsBusy() && pgConn.TxStatus() == 'I' {
		conn.Release()
		return
	}
	// Closing the raw socket aborts any pending read/drain rather than sending a clean Terminate
	// handshake; health probes run read-only statements outside any transaction, and pgconn's
	// asyncClose still sends CancelRequest on its own cancel socket.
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

// finishHealthRetirement owns the inherited BeforeClose hook (exactly once, after raw socket
// closure and before pgx Close/cleanup wait) and waits for pgconn's actual CleanupDone before
// giving back its place in healthRetirements and marking healthRetirementsDone. pgconn bounds its
// network cleanup at 15 s; a caller-supplied BeforeClose hook takes no context and carries no
// wall-time bound of its own.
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

// rawHealthConn unwraps tls.Conn (or any wrapper exposing NetConn) so closing a failed health
// connection closes the transport socket directly instead of waiting on TLS close_notify.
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

// listenerPoolSize bounds the pool Listener and Dedicated take their connections from. Four
// connections dial through it - the event stream relay's listener, held only while something
// subscribes to it, the events outbox's listener, the process's shared listener hub (pglisten.Hub,
// on which the document rooms' room sync, the delivery hub and cmd/dispatch's woken background
// loops are registered, one connection for all of their channels) and the document rooms' NOTIFY
// sender - and a fifth, the test hooks' (api/test_hooks_fanout.go), in dispatchd-test alone, the
// build with -tags testhooks that production never runs. Each connection is hijacked as soon as it
// is opened, so it leaves with its caller and the pool holds none between dials: what one bounds is
// dials in flight, not connections held. A caller redialling while another dials waits that dial
// out, which is what a loop that dials and then waits for notifications for the life of the process
// can afford, and what the sender's first send after a failure can afford too.
const listenerPoolSize = 1

// Listener returns one connection of its own for LISTEN, from a one-connection pool opened from the
// shared pool's configuration and hijacked, so it holds no shared connection. The caller closes it.
// Use Dedicated for a production listener so its role and application name are set.
func (p *Pool) Listener(ctx context.Context) (*pgx.Conn, error) {
	if err := p.conn.CheckContext(ctx, "Listener"); err != nil {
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
// because room sync discovers members by prefix. Other production listeners include the shared
// pool's application name, if set.
func (p *Pool) Dedicated(ctx context.Context, applicationName string) (*pgx.Conn, error) {
	if err := p.conn.CheckContext(ctx, "Dedicated"); err != nil {
		return nil, err
	}
	if kind, known := listenerKind(applicationName); known {
		if err := poolTable[kind].checkRoles(p.roles); err != nil {
			return nil, err
		}
		if kind != hubListener && kind != roomSyncSenderListener {
			applicationName = p.applicationName(applicationName)
		}
	}
	conn, err := p.Listener(ctx)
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

// LeasePoolSize bounds the pool the once-overall leases (duty.Exclusive), the intakes' holds
// (duty.Hold: the delivery intake's, the Legion state intake's and the CI intake's) and the
// keyword fill's hold are taken on, and the keyword fill's batches run on, in a process running all
// roles at the default size. The requirement is one connection per caller that can be using one at
// the same moment, and it is a caller and not a lease or a hold that needs one. Every caller below is
// of the worker role, so a process without it reserves none and opens no lease connection
// (LeaseCallersFor).
//
// Exclusive takes its connection before it learns whether the lease is held, so a pass that skips
// because the other process holds the lease holds a connection for that round trip too.
// Thirty-four names are leased. The sixteen timer loops also record each pass in duty_passes
// (migration 0115), in a row per lease and period:
//   - delivery-reconcile: the delivery reconcile.
//   - architecture-import: the architecture import.
//   - webhook-redelivery: the GitHub webhook redelivery sweep.
//   - ci-reconcile: the CI reconcile pass (cireconcile.Lease), beside the redelivery sweep in
//     what it recovers.
//   - document-compaction: the hourly document compaction sweep
//     (docs.Service.RunCompactionSweep), first tick at start, with or without NATS.
//   - block-index: the block-index reconciliation.
//   - refs-forms-one-source: the reference forms drain (docs.RefsFormsLease), at the block index's
//     pace, on a goroutine of its own, one lease for its five live queues and two bootstrap
//     queues and one pass of each active queue per tick.
//   - search-term-stats: the term-statistics refresh.
//   - issue-ask-repair: the repair of closed and reopened issues' asks (api.RunIssueAskRepair).
//   - suggestion-outcomes: the keyed writes' maintenance sweep (api.RunMaintenanceSweep).
//   - delivery-resume: the resume of owed deliveries (api.RunDeliveryResume), apart from the
//     maintenance sweep's lease.
//   - settlement-resumption: the document settlement resumption
//     (docs.Service.RunSettlementResumption).
//   - server-processes: the server process registry's prune (processes.RunPrune).
//   - text-tree-fill: the display tree fill (texttreefill.Run, texttreefill.fillLease).
//   - hnsw-freeze: the HNSW freeze (hnswfreeze.Lease).
//   - search-coverage-report: the search coverage report (embedqueue.RunReport).
//
// The three leased woken loops bring those loops' names to nineteen:
//   - reference-excerpts: the reference-excerpt reconciliation.
//   - edit-notices: the edit-notice sweep.
//   - legion-facts: the per-issue Legion facts (legionfacts.Lease), a pass on each of its three feeds' wakes,
//     one PassRetry after a pass that failed and one soon after a pass that ended holding an input
//     back.
//
// The other leased names are:
//   - ci-verify: every CI verify pass (cireconcile.VerifyLease), apart from a reconcile pass
//     that can hold its own lease for minutes.
//   - delivery-consumer-delivery-events and delivery-consumer-legion-state-events: one per
//     durable for its intake's take-over (delivery.consumerLease), the delivery intake's and the
//     Legion state intake's.
//   - key-fill: the fill of the rows' keys (api.RunKeyFill).
//   - meaning-vectors-fill: the meaning vector fill (api.RunMeaningVectorsFill).
//   - search-items-fill: the BM25 counts fill (api.RunSearchCounts).
//   - search-word-counts-fill: the search word counts' walk (api.RunSearchCounts), which
//     follows the BM25 counts fill in one job on one caller.
//   - anchor-artifact-spelling-fill: the anchor artifact spelling fill
//     (api.RunAnchorArtifactSpellingFill).
//   - parent-status-repair-once-ready, retire-plain-refresh-tokens and
//     fill-review-content-hashes: the three sequential boot repairs (bootRepairJobs in
//     cmd/dispatch), which share one caller.
//   - merge-window-reconcile: the merge window reconcile (delivery.WindowReconcile).
//   - merge-window-github-readiness-repair: event-driven reads that can run while a census holds its lease.
//   - merge-window-github-readiness-sweep: the independent completeness census and check reads.
//   - merge-window: the merge window's evaluator (mergewindow.Run).
//
// Each other name has one caller; each intake takes its own durable's name from its own goroutine, so each
// of them can be inside Exclusive at once.
// The key, meaning vector and anchor artifact spelling fills are not loops of a cadence: each runs
// until its progress reads done. Each holds a connection for its pass and retries after a failed or
// skipped pass; an operator can pause the key fill, and the meaning fill can pause while an operator
// takes a backup. Each connection goes back once its pass is done, so each fill is counted like any
// other caller.
// The search items worker (api.RunSearchItemsWorker) is not among them: each of its batches holds
// the lease search-items-worker for its own transaction alone (duty.TryTransactionLease,
// TryDrainSearchItemsQueue), on the shared pool's connection that runs the batch, so it takes no
// connection here, and a process whose try finds it held ends its pass. Nor is the search index
// compaction (api.RunSearchIndexCompaction), each of whose steps holds the lease
// search-index-compaction in the same way (CompactSearchIndex). Nor is the suggestion
// outcome sweep: it takes no lease, since the
// cursor row each of its pages holds for update serialises two processes by itself
// (api/suggestion_outcomes.go).
//
// The check states settler (api's runCheckStates) is one caller too, with leases of a name per
// issue rather than one name: each settle of an issue holds that issue's lease
// (check-states:<issue>) on a connection of this pool while its computation reads through the
// shared pool, which a connection of the shared pool held that long could not do
// (poolguard.ErrNestedAcquire). Its passes run one at a time on its one goroutine, the pass after
// each LISTEN of the process's hub that settles a mark whose notification no process received
// among them, so one connection serves it.
//
// Each of the two take-over intakes holds its durable's hold, every statement of which runs alone
// on a connection of this pool. Two can be in flight per intake at once: the hold's renewal
// goroutine (duty.Hold's renew, every 5 s, each bounded by the renew interval), and the intake's own
// goroutine (duty.HoldToken, duty.TryHold, SetToken, Release, one at a time), whose SetToken runs
// inside the take-over beside its lease's connection. That is four more callers. The CI copy,
// receipt, and repair holds each have two callers: renewal and the intake goroutine, with no
// take-over (delivery.ReserveCIIntakeLeases).
//
// The keyword fill (textversions.Run) holds a hold of its own, search-text-versions-fill, for as
// long as its process fills the keyword table. Its own goroutine takes and releases the hold and
// runs the fill's batches and reads on this pool, one statement or one batch's transaction at a
// time, and the hold's renewal goroutine renews it beside them, so a renewal never waits behind a
// batch: that is two more callers (textversions.LeaseCallers).
//
// LeasePoolSize is exactly those callers: the headroom is zero. A renewal that waited
// for a connection behind a compaction pass, which holds its lease for minutes, would see its hold
// reported lost at the loss deadline and the durable's delivery stop, so the next caller added
// here - a leased loop, or another hold - takes a connection of its own in this count. They
// cannot come from the shared pool: a lease is held for the whole pass, which is minutes for the
// compaction, and the shared pool's sharedPoolSize connections are what every request reads
// through. The document compaction holds only its lease here: each document it compacts reads and
// writes on the compaction pool (Pool.Compaction).
//
// The Legion state intake (legion.Intake) is three of those callers - its durable's consumer
// lease, its hold's statements and its hold's renewal (legion.ReserveLeases) - the keyword fill's
// hold two more, the CI verify loop one more, the reference forms drain one more, the per-issue
// Legion facts one more, the merge window reconcile one more, the merge window's evaluator one
// more, the BM25 counts fill and the search word counts' walk one more, the anchor artifact spelling
// fill one more, the meaning vector fill one more, the key fill one more, the check states settler
// one more, the HNSW freeze one more, the delivery resume one more, the three sequential boot repairs
// one more, the three CI intake holds and renewals six more, the push sender's hold and renewal two
// more, and the search coverage report one more. The search upkeep (upkeep.LeaseCallers) and the
// embedding queue (embedqueue.LeaseCallers) hold one hold each and renew it: four more, all of the
// worker role.
// The parent status repair before a process serves uses issue owner locks instead of a lease.
// The HNSW freeze also opens one direct work connection (HNSWFreezeConnections).
// The merge window readiness repair and sweep reserve two more leases.
// A process running all roles at the default sizes opens at most 142 connections
// (ConnectionsPerProcess, including healthRetirementAllowance). Count serving, surge and terminating
// pods and other clients together, and read SHOW max_connections before changing replica or roll
// limits.
//
// Each caller of a process's roles reserves one of these connections by name before the server
// starts any of its loops, whether or not this configuration runs that loop (LeaseCallers.For,
// cmd/dispatch/startup_leases.go), and the server refuses to serve unless the reservations are exactly the callers its roles declare (LeaseCallers.Complete).
// So a leased loop or a hold added without a declared caller, and a declared caller that reserves
// nothing, stops the process at its start rather than leaving a renewal to wait behind a pass that
// runs for minutes.
//
// The check sees only callers that reserve a name. For hands every name the same pool, so a
// goroutine added inside a caller that has reserved already, and one reservation passed to a
// second consumer, take a connection nothing counted, and the count still matches: each caller
// that can hold a connection while another does needs a reservation of its own.
const LeasePoolSize = 50

// Leases is the registry of the lease pool's callers. A periodic maintenance loop takes the
// connection it holds its lease on here, so that only one process runs each pass
// (duty.Exclusive): the lease is a session-level advisory lock, so it lives on one connection for
// the length of the pass and dies with it; a connection of the shared pool held that long would
// be one fewer for every request, and a pass that then read through the shared pool - which is
// what a pass does - would be a caller holding two of its connections (poolguard.ErrNestedAcquire). The
// intakes - the delivery intake and the Legion state intake - and the keyword fill take and renew
// their holds here too (duty.Hold), so a renewal never waits behind a request for a shared
// connection, and the keyword fill writes its batches here beside its hold.
//
// The registry is available before its database pool opens. Every call returns
// the same registry, so all reservations count in the same place.
func (p *Pool) Leases() (*LeaseCallers, error) {
	if err := p.refuseOnRequest("the loop leases pool"); err != nil {
		return nil, err
	}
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
		return nil, poolTable[leasesPool].noCaller(p.roles)
	}
	opened, err := p.openSeparateForRoleLocked(&p.leases, poolTable[leasesPool], p.poolSizes[leasesPool], nil, closeWhenContextEnds)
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
// These callers use the raw pool (RawLeasePool), which tracks nothing: shutdown joins the intakes
// and keyword fill before closing the pool, and hold statements are not leased callbacks.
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

// Reserved is the names that have reserved a connection, in the order they took it.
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
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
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

// RegistryPoolSize returns the maximum number of connections in the server process registry's pool.
func RegistryPoolSize() int32 { return registryPoolSize }

// ListenerConnections counts the production listener rows for all roles: the shared hub,
// room-sync sender, event relay and outbox LISTEN. The event relay holds its listener only while
// subscribed. The test hooks' fan-out is not included because only dispatchd-test holds one.
const ListenerConnections = int(poolKindCount - hubListener)

// HNSWFreezeConnections counts the one direct per-pass connection on which hnswfreeze
// reads the catalog and vacuums heaps. It is separate from both the lease and request pools,
// and remains one connection at every test budget. Only a process whose roles run the HNSW freeze
// opens it (the pool table's row "HNSW freeze").
const HNSWFreezeConnections = 1

// IndexBuildConnections is the pool the background index builds of a process whose roles include
// worker take their connections from (the pool table's row "background index builds"): the owed
// index build (BuildOwedIndexes) and the search index build (BuildSearchIndexes) each hold two
// through a build, the session that holds its key and the lock watch that reads what that session
// waits for, and the meaning graph pass (BuildMeaningVectorIndexes) holds one, the session that
// holds its key and starts its builds, so all three can hold theirs at once. The graph builds that
// the pass starts, up to twice DISPATCH_MEANING_GRAPH_BUILD_CPUS, and their lock watches are more
// than a pool of a fixed size can hold, so they run on the shared pool (graphPassReserve). In
// such a process the shared pool's setting counts these, set or not, so the shared pool is the
// setting less these (PoolRow.indexBuildsShare), and like the HNSW freeze's connection the pool is the
// same at every test budget. A store whose roles do not include worker opens no such pool: its
// builds take their session and their lock watch from the shared pool, as the index retirement
// (RetireIndexes) does in every process.
const IndexBuildConnections = 6

// HealthRetirementConnections is the health retirement allowance (healthRetirementAllowance) as
// ConnectionsPerProcess counts it: backends of failed health connections still closing beside the
// health pool's own, which no pool's size holds, so no pool's gauge carries them.
const HealthRetirementConnections = healthRetirementAllowance

// ConnectionsPerProcess is the connection budget for a process running all roles at their default
// sizes, ConnectionsFor of all roles: every pool's size - the shared pool, its setting's default
// less the background index builds' pool, the rooms, document checks, room-appends, health, lease,
// outbox, delivery relay, compaction, display-tree-fill and GitHub GraphQL pools, the background
// index builds' pool (IndexBuildConnections), the registry's own pool (processes.Register), the
// event horizon's (Horizon) and the event wakes' (EventWakes) - the one-backend health retirement
// allowance (healthRetirementAllowance) for a retiring health backend overlapping a replacement, the listener connections it may hold at once
// (ListenerConnections), which the listener pool dials and hands off rather than holds, and the
// HNSW freeze's direct connection (HNSWFreezeConnections). Transient PostgreSQL cancel sockets are
// not server backends and are outside this count. A process given larger sizes opens more;
// ConnectionsFor gives the demand of other role sets and sizes. A test process given
// DISPATCH_TEST_POOL_BUDGET opens at most that budget instead (ScaledPoolSizes). The server's
// start check multiplies ConnectionsFor of its roles at its pool sizes by
// DISPATCH_CONNECTION_PROCESSES and refuses to start when the product passes
// DISPATCH_CONNECTION_BUDGET (cmd/dispatch, collectConnectionBudget). Four kinds of connection are
// not in it. One whose statement still runs 15 s after its connection closes leaves its pool then,
// so the pool can open another. A connection whose session-level advisory lock could not be
// released (duty.FreeSessionLock, duty.FreeSessionUnlock), or whose room append could not be rolled
// back, leaves its pool and is closed within 15 s, and until then the pool can open another. While
// a migration runs, the migration runner's lock watch (pgmigrate's Locking.watchExec) dials a
// connection of its own beside the migration's, to read what the migration's backend waits for, and
// closes it when the migration's statement returns. And a concurrent index build that a stopping
// worker process leaves running keeps its backend past the process (buildOutlivingContext): one for
// each of the search and owed index builds, each kept to one at a time by the key the backend
// holds, and up to twice DISPATCH_MEANING_GRAPH_BUILD_CPUS for the meaning graphs, which
// MeaningGraphBuildsKey keeps to the builds of one pass. So a deployment declares the last two to
// the infra component's connection budget as process kinds of their own (otherProcesses): the lock
// watch once, since one migration runs at a time, and the outlived builds four times at the default
// of one graph build CPU.
const ConnectionsPerProcess = workerSharedPoolSize + RoomsPoolSize + DocumentChecksPoolSize + roomAppendsPoolSize + healthPoolSize + healthRetirementAllowance + LeasePoolSize + outboxPoolSize + relayPoolSize + compactionPoolSize + textTreePoolSize + registryPoolSize + horizonPoolSize + eventWakesPoolSize + ListenerConnections + HNSWFreezeConnections + IndexBuildConnections + 2*githubGraphQLLanePoolSize

// PoolLimits is how many connections each of a Dispatch process's own pools may hold: the shared
// pool and the separate pools Pool opens on demand (Pool.Sizes). Only a test process given a
// connection budget holds them below what its roles and pool-size settings give (WithPoolBudget,
// ScaledPoolSizes), so that the Dispatch processes a test suite starts fit a test server too small
// for production's. The health probe's pool and retirement allowance, the registry's pool, the
// event wakes' pool, the HNSW freeze's direct connection, the background index builds' pool and the
// listener connections are the same whatever the budget (unscaledConnections), so none of them is
// here.
type PoolLimits struct {
	Shared                int32
	Rooms                 int32
	DocumentChecks        int32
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
	Shared: workerSharedPoolSize, Rooms: RoomsPoolSize, DocumentChecks: DocumentChecksPoolSize, RoomAppends: roomAppendsPoolSize, Leases: LeasePoolSize,
	Outbox: outboxPoolSize, Relay: relayPoolSize, Compaction: compactionPoolSize, TextTrees: textTreePoolSize,
	Horizon:           horizonPoolSize,
	GitHubGraphQLBulk: githubGraphQLLanePoolSize, GitHubGraphQLTargeted: githubGraphQLLanePoolSize,
}

// minimumPoolSizes is the smallest size at which each pool still serves every caller without a
// deadlock, the floor ScaledPoolSizes keeps it at:
//
//   - Shared, 3: a caller that holds a connection asks for no second one on the same context
//     (poolguard.ErrNestedAcquire), except these. The decisions step holds one for its session lock
//     and waits, until it is served, for another for each statement or transaction of its pass
//     (docs.DecisionStep, acquireStepConn); a process runs one step. The files backfill
//     (files.BackfillRows) does the same for its lock, in a command of its own that builds no graph.
//     An index build's lock watch, and a holder's diagnosis after a timed-out wait, wait for theirs
//     only within a bound (indexBuildWatchConn), and a watch then keeps it until the statement
//     ends. A search's helper waits a few milliseconds (meaningArmsAcquireWait), and the inbox read
//     gives its second connection up where its first half ends before it has one (inbox.Read).
//     The meaning graph builds of a worker process (BuildMeaningVectorIndexes) can hold theirs for
//     hours: one for each build in flight, at most 2 × DISPATCH_MEANING_GRAPH_BUILD_CPUS, and one
//     for each build's lock watch. Together they leave two connections of the pool to all other
//     callers (graphPassReserve), one for the decisions step's lock and one for whoever has a
//     statement to run: in a pool too small for a watch beside each build the builds run without
//     one, and in a smaller pool fewer of them are in flight. The pass waits for a build's
//     connection only within a bound, and a pass that can start nothing, for want of a connection or
//     because a key it probes is held, ends once nothing of its own is in flight. So at three
//     connections the graphs build one at a time, and no caller waits for them to end: each is
//     served once a caller that asks for no second connection gives its own back.
//     The pass's own session, and the sessions and lock watches of the other background index
//     builds, come from a pool of their own there (IndexBuildConnections).
//   - Rooms, 1: a load takes no lock and always finishes (RoomsPoolSize).
//   - DocumentChecks, 1: a check or a fetch takes no lock and no other connection (DocumentChecksPoolSize).
//   - RoomAppends, 1: a batch takes no other connection, and no holder of a document's lock waits
//     for one of these (roomAppendsPoolSize).
//   - Leases, 3: an intake's take-over holds its consumer lease's connection while its SetToken
//     takes a second (LeasePoolSize), and the two intakes - the delivery intake and the Legion
//     state intake, which runs with or without the GitHub App - take their durables over
//     independently, so two connections can be held while both take-overs wait for a third. Every
//     other caller, the CI intake's hold among them, holds one at a time.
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
var minimumPoolSizes = PoolLimits{Shared: 3, Rooms: 1, DocumentChecks: 1, RoomAppends: 1, Leases: 3, Outbox: 1, Relay: 1, Compaction: 1, TextTrees: 1, Horizon: 1, GitHubGraphQLBulk: 1, GitHubGraphQLTargeted: 1}

// testHooksListenerConnections is the listener connection a process holds beyond
// ListenerConnections in dispatchd-test: the test hooks' fan-out (api/test_hooks_fanout.go). No
// deployment runs dispatchd-test, so ConnectionsPerProcess leaves it out; DISPATCH_TEST_POOL_BUDGET
// applies only to a test process, which runs dispatchd-test, so its budget counts this connection.
const testHooksListenerConnections = 1

// ConnectionsPerTestProcess is the most connections one Dispatch process a test starts opens at
// production's pool sizes: ConnectionsPerProcess and the test hooks' listener
// (testHooksListenerConnections), which dispatchd-test holds. For a production build a test starts
// it is one more than that build opens, an upper bound. It is the smallest connection budget that
// keeps production's sizes (ScaledPoolSizes).
const ConnectionsPerTestProcess = ConnectionsPerProcess + testHooksListenerConnections

// unscaledConnections is what a process given a connection budget reserves outside PoolLimits,
// whatever its budget: the health probe's pool and retirement allowance, the registry's pool, the
// event wakes' pool, the HNSW freeze's direct connection, the background index builds' pool and one
// connection per listener it may hold at once, the test hooks' included.
const unscaledConnections = healthPoolSize + healthRetirementAllowance + registryPoolSize + eventWakesPoolSize + ListenerConnections + testHooksListenerConnections + HNSWFreezeConnections + IndexBuildConnections

// MinBudget is the fewest connections a test process can be given (WithPoolBudget): every pool at
// its minimum (minimumPoolSizes) and the connections no budget scales (unscaledConnections).
func MinBudget() int { return unscaledConnections + minimumPoolSizes.total() }

// ScaledPoolSizes is the pool sizes of a test process that may open budget connections to Postgres
// in all, the test hooks' listener among them. Every pool starts at its minimum
// (minimumPoolSizes); what the budget leaves beyond the minimums and the connections no budget
// scales (unscaledConnections) is shared among the pools in proportion to what each gives up from
// its production size, rounded down, and the connections the rounding leaves go one each to the
// pools it took most from, so the sizes use the whole budget. A budget that holds production's
// sizes gets exactly them. A budget below MinBudget is refused. Open holds each pool to the lesser
// of this size and the one its roles and pool-size settings give (effectivePoolSizes.within), so a
// budget never opens a pool its roles do not open, and never grows one. A budget can hold a pool
// below the floor its setting accepts (PoolRow.FloorFor), since minimumPoolSizes is what a test
// process needs to make progress, not what a deployment needs to serve: the outbox at 1 below its
// 2, and the lease pool at 3 below the lease callers its roles declare, whose callers take turns
// (LeaseCallers.Complete). The shared pool's minimum, 3, is the pool its setting's floor opens in
// every process, and the background index builds' pool is never scaled (unscaledConnections).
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
	// The order the fields are in breaks a tie, so one budget always gives the same sizes.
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
var limitKinds = [...]poolKind{sharedPool, roomsPool, documentChecksPool, roomAppendsPool, leasesPool, outboxPool, relayPool, compactionPool, textTreesPool, horizonPool, githubGraphQLBulkPool, githubGraphQLTargetedPool}

// fields is every size in s, in the order PoolLimits declares them.
func (s *PoolLimits) fields() []*int32 {
	return []*int32{&s.Shared, &s.Rooms, &s.DocumentChecks, &s.RoomAppends, &s.Leases, &s.Outbox, &s.Relay, &s.Compaction, &s.TextTrees, &s.Horizon, &s.GitHubGraphQLBulk, &s.GitHubGraphQLTargeted}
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

// relayPoolSize bounds the pool the delivery relay works through: the reads of a relay
// (api.Background.RelayIntent), its claim transactions, its settle, the outbox's fence inside
// that settle, and the intent pass and claim renewal that drive it (outbox.Deps.IntentStore).
// Four, the lanes the intent pass relays at once (outbox.intentPassWorkers, which is
// outbox.concurrentBatches). A lane relays up to four of its intents side by side
// (outbox.chainRelayWindow), so a pass can have up to sixteen relays in flight on these four
// connections, and a burst to one session, which is one lane, can take all four. Each relay holds
// a connection only for one statement or one short transaction at a time, so the relays in flight
// take turns on them; a relay that finds all four held - one of the pass's, or one an event's own
// batch sends - waits for a connection of this pool, never for a request's.
//
// It is the case Outbox and Horizon already answer. Under load the API's requests queue for the
// shared pool's connections, and every statement of a relay queued behind them holds back the
// post it is sending: a burst of 40 direct messages to one session grew the shared pool from
// about 12 connections to 41, each built on demand and one at a time, and the relay's first send
// began 1.8 s after the burst committed, so 39 of the 40 creates waited out the second their
// request gives the relay and answered pending. On a pool of its own the relay waits for none of
// those connections and holds none a request could use, and that same burst sent at once.
const relayPoolSize = 4

// relayApplicationName is how a connection of the delivery relay's pool (OpenRelay) names itself
// in pg_stat_activity, as the room, health and compaction pools' connections do, so a reader of
// the database's sessions tells a relay's statement from a request's.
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
	if _, err := p.openSeparateLocked(&opened, row, p.poolSizes[relayPool], nil, func(config *pgxpool.Config) {
		config.MinConns = config.MaxConns
	}); err != nil {
		return err
	}
	p.relay.Store(opened)
	return nil
}

type relayPoolKey struct{}

// OnRelayPool marks ctx so that every statement this pool sends under it runs on the delivery
// relay's pool (relayPoolSize) rather than on the shared pool: a read, a connection it hands out
// (Acquire, AcquireFunc), a copy, a batch, and a transaction that Begin or BeginTx opens with
// every statement of that transaction. The relay marks its own context (api.relayIntent) and so
// do the intent pass and the renewal of the claims it holds (internal/dispatch/outbox), so a
// statement of a relay runs there wherever it is written.
//
// The mark changes which pool a statement takes its connection from and nothing else: the
// nested-acquire guard and the hold marks are the same under it, since a relay still holds one
// connection at a time (poolguard.ErrNestedAcquire).
//
// A pool with no relay pool open ignores the mark and sends the statement on the shared pool, as
// a Pool that NewPool wrapped around another pool does - the Outbox and TextTrees views, which
// nothing opens a relay pool on - and as this pool does before the boot opens one. So does a
// read-only transaction a decorator opens with Conn.BeginRead. AcquireAllIdle takes the shared
// pool's idle connections whatever the mark: its one caller is a test of that pool.
func OnRelayPool(ctx context.Context) context.Context {
	return context.WithValue(ctx, relayPoolKey{}, true)
}

// pgxFor is the pgx pool a statement sent under ctx runs on: the delivery relay's where ctx
// carries the relay mark and this pool has one open, and the shared pool otherwise.
func (p *Pool) pgxFor(ctx context.Context) *pgxpool.Pool {
	if marked, _ := ctx.Value(relayPoolKey{}).(bool); marked {
		if relay := p.relay.Load(); relay != nil {
			return relay
		}
	}
	return p.pool
}

// compactionPoolSize bounds the pool a document's compaction reads and writes through. A
// compaction holds one connection at a time - its read transaction, then, after a fold that holds
// none, its write under the document's lock - so one would serve one compaction; two let a second
// compaction (a room closing while another compacts) read while the first writes.
const compactionPoolSize = 2

// Compaction is where a document's compaction takes its connections: the repeatable-read
// transaction it reads the rows to fold in, and the connection it holds the document's advisory
// lock on while it writes the fold back. Compaction is housekeeping. On the shared pool its write
// would hold a connection every request reads through while it waits for the document's lock, and
// on the rooms pool its read would queue a room's load behind a log it is folding; on a pool of
// its own it takes neither. Like the rooms pool it is outside the nested-acquire guard, because a
// separate pool cannot close the cycle the guard prevents.
func (p *Pool) Compaction() (*pgxpool.Pool, error) {
	return p.separate(&p.compaction, compactionPool, nil)
}

// compactionApplicationName is how a connection of the compaction pool (Pool.Compaction) names
// itself in pg_stat_activity, as the room pools' do, so a reader of the database's sessions - the
// load harness's count of the shared pool's share among them - tells a compaction from a request.
const compactionApplicationName = "dispatch-compaction"

// textTreePoolSize bounds the pool the background display tree fill reads and writes through
// (texttreefill). A pass reads its next batch of texts only once the batch before it has been
// stored, and stores a batch with at most two readings in flight (texttreefill.fillWorkers,
// which is fewer on a pod with fewer than three cores), so two connections are every connection
// it can use.
const textTreePoolSize = 2

// TextTreeStatementTimeout is the statement_timeout of every connection of the display tree
// fill's pool (Pool.TextTrees), which Postgres holds each of the fill's statements to and ends
// with 57014 past it. The reads that take a batch's rows and texts by key and the inserts of the
// trees are each sized to take seconds (texttreefill's fillBatch and fillChunk), so one still
// running after a minute is one the database is too loaded to answer, and the pass that sent it is
// better ended - its next tick starts again at its cursor - than left holding a backend for as long
// as the load lasts. The count of the rows left that a pass makes as it begins grows with the tables
// instead (texttreefill's rowsLeft): one past the minute is logged as a warning and the pass goes on
// without it. The retention sets its own bounds: on a detach, 14 s on each lock wait and 55 s on
// the statement, set on its connection and reset to this one after it (withDetachTimeouts), and
// 10 min on a DROP, local to its transaction (DropTextTreePartitionsBelow).
// The requests' reads and stores of trees run on the shared pool, which this does not bound.
const TextTreeStatementTimeout = time.Minute

// textTreeSessionSettings are the settings each connection of the display tree fill's pool sends
// beside sessionSettings: its statement timeout, as StatementTimeout holds it, in the milliseconds
// Postgres reads a bare number as.
var textTreeSessionSettings = map[string]string{
	"statement_timeout": strconv.FormatInt(StatementTimeout(TextTreeStatementTimeout).Milliseconds(), 10),
}

// TextTrees is where the background display tree fill takes its connections: the reads that take
// a batch's rows and texts by key, the count of the rows left that a pass makes as it begins, the
// inserts of the trees and the retention's detaches and drops of partitions. The
// fill is housekeeping that can run for long - its first pass of a version reads the rows of every
// kind of text but the document versions, and rests after each batch as long as the batch ran - so on
// the shared pool it would hold a connection every request reads through for that whole time, and on
// the compaction pool it would queue a document's fold behind a batch of markdown readings.
// Unlike the rooms and compaction pools it is inside the nested-acquire guard, because the fill
// reaches it through this type and stores its trees through texttrees.Table, which takes a *Pool:
// the fill drains each batch's cursor before it stores anything, so it never asks for a second
// connection while it holds one.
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

// horizonPoolSize bounds the pool the event log's safe horizon (events.Horizon) works through. The
// server keeps one Horizon on it, whose concurrent callers share the one observation in flight, so one
// connection serves the observations, but for one its callers passed over once its statements ran
// past the Horizon's bound: that one holds its connection until it ends, the one started in its
// place takes the other, and a third observation or a mark waits for a connection on its
// caller's context. The other statements the Horizon runs share both connections with it: the
// stall diagnosis and the write of the proven horizon (event_horizon), which run once the callers
// that joined an observation have their answer (the write before the caller that started it has
// its own), and the reads every GET /auth/whoami and the relay's first start make (a mark, the
// oldest transaction that can write the event log, the persisted horizon), each one statement.
const horizonPoolSize = 2

// Horizon is the pool the event log's safe horizon (events.Horizon) takes its observations, its
// marks and the reads beside them, its stall diagnosis and its persist write through. The event
// stream relay and a references read since a cursor read the event log only up to what an
// observation has proven safe. Under load the API's requests queue for the shared pool's
// connections, and an observation queued behind them holds back the live stream and the other
// readers that read up to the safe horizon; on a pool of its own it waits for none of them, and
// holds no connection a request could use. Like the rooms pool it is outside the nested-acquire
// guard, because a separate pool cannot close the cycle the guard prevents: none of those statements
// (each one batch or one row) asks for a second connection while it holds one.
func (p *Pool) Horizon() (*pgxpool.Pool, error) {
	return p.separate(&p.horizon, horizonPool, nil)
}

func (p *Pool) wrapSeparate(pool *pgxpool.Pool) *Pool {
	return (&Pool{pool: pool, roles: p.roles, poolSizes: p.poolSizes, baseAppName: p.baseAppName, turns: p.turns}).under(p.decorators)
}

const eventWakesPoolSize = 1

// EventWakes is the pool of the process's events.LogWaker alone, whose reads wake every reader of
// the event log. It holds one connection, since the waker runs one statement at a time and cancels
// one that outlasts its bound. The horizon's pool would not do: requests take its connections too
// (a mark for each GET /auth/whoami), and an observation its callers passed over holds one until it
// ends. A connection the waker loses is dialed again by its next read. Like the other separate
// pools it is outside the nested-acquire guard, since the waker holds nothing while it asks for a
// connection.
func (p *Pool) EventWakes() (*pgxpool.Pool, error) {
	return p.separate(&p.eventWakes, eventWakesPool, nil)
}

// githubGraphQLPool supplies sessions for one lane. Cooldown queries use the shared pool.
func (p *Pool) githubGraphQLPool(bulk bool) (*pgxpool.Pool, error) {
	if bulk {
		return p.separate(&p.githubGraphQLBulk, githubGraphQLBulkPool, nil)
	}
	return p.separate(&p.githubGraphQLTargeted, githubGraphQLTargetedPool, nil)
}

// IndexBuilds is the pool the background index builds of a process whose roles include worker take
// their session and their lock watch from (IndexBuildConnections): two connections each for the
// owed index build and the search index build, and one for the meaning graph pass, each held for a
// whole build or pass, which can run for hours. On the shared pool they would hold connections every
// request reads through for that whole time. It refuses where the roles do not include worker,
// whose builds take all of theirs from the shared pool. Like the rooms pool it is outside the
// nested-acquire guard: a build holds its session while its lock watch takes a second connection of
// this pool. The meaning graph pass holds its session while it waits for a shared connection for a
// build, but only within the store's Timeout, and no holder of a shared connection waits for one of
// these, so the two pools cannot deadlock.
func (p *Pool) IndexBuilds() (*pgxpool.Pool, error) {
	return p.separate(&p.indexBuilds, indexBuildsPool, nil)
}

const (
	graphQLTargetedLane = iota
	graphQLBulkLane
)

var graphQLLaneNames = [...]string{"targeted", "bulk"}

// RegisterGitHubGraphQLMetrics exposes observations of a full lane at connection acquisition.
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
	// This request already acquired a connection. Each other holder clears its entry before
	// returning its connection, so at least one entry is free.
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

// graphQLLocalSlot returns a process-local gate. All clients on the same store pool use it,
// even if they have separate rate-limit stores. Only a known GitHub installation gets a gate.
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

// TakeGraphQLSlot takes a local gate before it acquires a session and takes the cross-process
// advisory lock. A local waiter uses no session, so one installation cannot fill a lane's pool.
// The caller defers release until it has processed its GitHub response.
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
	if err := ExecSessionLockWait(ctx, conn.Conn(), `select pg_advisory_lock(`+graphQLSlotSQLKey+`)`, installation, bulk); err != nil {
		p.forgetGraphQLConnection(lane, index)
		conn.Release()
		return nil, err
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
func (p *Pool) separate(field **pgxpool.Pool, kind poolKind, settings map[string]string, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	return p.openSeparate(field, poolTable[kind], p.poolSizes[kind], settings, configure...)
}

func (p *Pool) listenerPool() (*pgxpool.Pool, error) {
	return p.openSeparate(&p.listen, PoolRow{Name: "listener", Roles: roles.All}, listenerPoolSize, nil, closeWhenContextEnds)
}

func (p *Pool) openSeparate(field **pgxpool.Pool, row PoolRow, size int, settings map[string]string, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	if err := p.refuseOnRequest("the " + row.Name + " pool"); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.openSeparateForRoleLocked(field, row, size, settings, configure...)
}

func (p *Pool) openSeparateForRoleLocked(field **pgxpool.Pool, row PoolRow, size int, settings map[string]string, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	if p.closed {
		return nil, ErrPoolClosed
	}
	if err := row.checkRoles(p.roles); err != nil {
		return nil, err
	}
	return p.openSeparateLocked(field, row, size, settings, configure...)
}

// healthPool is separate for the health probe's pool, whose close rule is its own: it opens and
// is handed out while Close waits for the other pools' connections, and refuses once Close has
// closed every other pool (healthClosed), so Healthy answers for as long as Close waits.
//
// Acquire-time ping is disabled on this pool alone: each health probe executes its own statement
// immediately after Acquire, whereas a ping cancelled inside Acquire is destroyed by pgxpool where
// no caller can close the socket or hijack the slot. runHealthProbe instead retries once, on a
// fresh connection within the same context, a probe whose first attempt left its connection
// closed: an idle connection whose socket closed, or whose backend the server ended while it sat
// idle (FATAL 57P01, 57P05).
func (p *Pool) healthPool() (*pgxpool.Pool, error) {
	if err := p.refuseOnRequest("the health probe pool"); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.healthClosed {
		return nil, ErrPoolClosed
	}
	row := poolTable[healthPool]
	if err := row.checkRoles(p.roles); err != nil {
		return nil, err
	}
	return p.openSeparateLocked(&p.health, row, row.Default, nil, closeWhenContextEnds, func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	})
}

// openSeparateLocked is the pool held at field, opened when there is none from separateConfig, which
// refusePrepared, unless row says that the pool sends through the Conn, and then each configure
// function adjust before the pool opens. Its caller holds mu and has checked the pool's roles and
// close state.
func (p *Pool) openSeparateLocked(field **pgxpool.Pool, row PoolRow, size int, settings map[string]string, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	if *field != nil {
		return *field, nil
	}
	config := p.separateConfig(size, row.Name, row.applicationName, settings)
	if !row.throughConn {
		p.refusePrepared(config, row.Name)
	}
	for _, fn := range configure {
		fn(config)
	}
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open %s pool: %w", row.Name, err)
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
	config := p.separateConfig(row.Default, row.Name, row.applicationName, nil)
	p.refusePrepared(config, row.Name)
	return config, nil
}

func (p *Pool) refusePrepared(config *pgxpool.Config, name string) {
	method, prepare := "Acquire from the "+name+" pool", config.PrepareConn
	config.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		if err := p.conn.CheckContext(ctx, method); err != nil {
			return true, err
		}
		if prepare == nil {
			return true, nil
		}
		return prepare(ctx, conn)
	}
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
func (p *Pool) separateConfig(size int, name, applicationName string, settings map[string]string) *pgxpool.Config {
	config := p.ConfigNamed(name)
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

// Close closes the shared pool and its separate pools. It waits for acquired connections to
// come back, except for cancelled lease callbacks still running at the armed exit deadline.
// Healthy answers while Close waits, because Close closes the health probe's pool last and then
// waits for any in-flight health retirement registered before its pool permit was freed. A
// caller-supplied BeforeClose hook on a retiring health connection has no context and therefore
// carries no wall-time bound of its own. Use keeps counting the closing pools' connections. No
// other separate pool opens or is handed out once Close has begun.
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
	separates := p.separatePoolsLocked()
	leaseCallers, leaseExit := p.leaseCallers, p.leaseExit
	// The registry goes with the pool its reservations were on: a caller after the close is
	// told the pool is closed rather than handed a reservation on a pool nothing serves.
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
	// health.Close waited for every acquired health connection to be released or hijacked, and
	// releaseOrRetireHealthConn adds each retirement to healthRetirementsDone under mu before
	// calling Hijack, so this Wait joins every retirement still running and no new one can start.
	p.healthRetirementsDone.Wait()
}

func (p *Pool) separatePoolsLocked() []*pgxpool.Pool {
	pools := []*pgxpool.Pool{p.rooms, p.documentChecks, p.roomAppends, p.listen, p.leases, p.outbox, p.relay.Load(), p.compaction, p.textTrees, p.horizon, p.eventWakes, p.indexBuilds, p.githubGraphQLBulk, p.githubGraphQLTargeted}
	for _, request := range p.requests {
		pools = append(pools, request.pool)
	}
	return pools
}

// Reset closes every connection of the shared pool and of each separate pool it has opened, as
// pgxpool's Reset does, and leaves them open: an idle connection closes now, one in use when it
// comes back, and the next Acquire opens a new one. A test copies its database with it
// (storetest.Twin), since CREATE DATABASE refuses a template another session is connected to.
func (p *Pool) Reset() {
	p.mu.Lock()
	pools := append(p.separatePoolsLocked(), p.pool, p.health)
	p.mu.Unlock()
	for _, pool := range pools {
		if pool != nil {
			pool.Reset()
		}
	}
}

// Config returns a copy of the pool's configuration.
func (p *Pool) Config() *pgxpool.Config { return p.pool.Config() }

// ConfigNamed is Config for a pool or a connection of its own, which reports each of its sessions that Postgres ends for
// sitting idle in a transaction (WithIdleSessionEnded), and counts the cancels of its statements (StatementCancels), under
// name.
func (p *Pool) ConfigNamed(name string) *pgxpool.Config {
	config := p.pool.Config()
	if p.idleSessionEnded != nil {
		config.ConnConfig.OnPgError = reportingIdleSessionEnds(name, p.onPgError, p.idleSessionEnded)
	}
	if p.cancels != nil {
		p.cancels.countAs(name, config)
	}
	return config
}

// Stat reports the pool's current connection counts.
func (p *Pool) Stat() *pgxpool.Stat { return p.pool.Stat() }

// PoolStats is one open pool's connection counts and the cancels of its statements. Cancels is nil
// until the pool has opened a connection, and on a pool that keeps pgx's close
// (AbortedStatementBound): health, room-appends, listen and leases.
type PoolStats struct {
	Name    string
	Stat    *pgxpool.Stat
	Cancels *StatementCancels
}

// Stats reports the connection counts of p, of each request pool beside it and of every opened
// separate pool, in one fixed order. An unopened separate pool is omitted and never opened by
// reading Stats, so scraping it opens no connection. A pool that serves the requests itself is named
// "requests"; beside a request pool, which then has that name, p is "system".
func (p *Pool) Stats() []PoolStats {
	p.mu.Lock()
	type entry struct {
		name       string
		configured string
		pool       *pgxpool.Pool
	}
	entries, own := make([]entry, 0, 17), "requests"
	for _, request := range p.requests {
		entries, own = append(entries, entry{"requests", requestPoolName, request.pool}), "system"
	}
	entries = append(entries, []entry{
		{own, poolTable[sharedPool].Name, p.pool},
		{"rooms", poolTable[roomsPool].Name, p.rooms},
		{"document-checks", poolTable[documentChecksPool].Name, p.documentChecks},
		{"room-appends", poolTable[roomAppendsPool].Name, p.roomAppends},
		{"health", poolTable[healthPool].Name, p.health},
		{"listen", "", p.listen},
		{"leases", poolTable[leasesPool].Name, p.leases},
		{"outbox", poolTable[outboxPool].Name, p.outbox},
		{"relay", poolTable[relayPool].Name, p.relay.Load()},
		{"compaction", poolTable[compactionPool].Name, p.compaction},
		{"horizon", poolTable[horizonPool].Name, p.horizon},
		{"event-wakes", poolTable[eventWakesPool].Name, p.eventWakes},
		{"text-trees", poolTable[textTreesPool].Name, p.textTrees},
		{"index-builds", poolTable[indexBuildsPool].Name, p.indexBuilds},
		{"github-graphql-bulk", poolTable[githubGraphQLBulkPool].Name, p.githubGraphQLBulk},
		{"github-graphql-targeted", poolTable[githubGraphQLTargetedPool].Name, p.githubGraphQLTargeted},
	}...)
	p.mu.Unlock()

	stats := make([]PoolStats, 0, len(entries))
	for _, entry := range entries {
		if entry.pool != nil {
			stats = append(stats, PoolStats{Name: entry.name, Stat: entry.pool.Stat(), Cancels: p.cancels.read(entry.configured)})
		}
	}
	return stats
}

// ConnectionUse is how many connections of the shared, document-rooms, document-checks and
// room-appends pools are in use, and how many those pools have taken back since they opened, whether returned or
// discarded. The health probe's pool is left out: it is how a caller asks whether the database
// answers.
type ConnectionUse struct {
	InUse    int32
	Returned int64
}

// Use reports connection use across this pool, its request pools and document pools.
func (p *Pool) Use() ConnectionUse {
	p.mu.Lock()
	pools := []*pgxpool.Pool{p.pool, p.rooms, p.documentChecks, p.roomAppends}
	for _, request := range p.requests {
		pools = append(pools, request.pool)
	}
	p.mu.Unlock()
	var use ConnectionUse
	for _, pool := range pools {
		if pool == nil {
			continue
		}
		stat := pool.Stat()
		use.InUse += stat.AcquiredConns()
		use.Returned += stat.AcquireCount() - int64(stat.AcquiredConns())
	}
	return use
}

// RoomPoolStats is the document-rooms and the room-appends pools' Stat, each nil while its pool
// has not been opened: reading them opens neither, so a reader of the room figures costs no
// connection.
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

// Query runs a query on a pooled connection. The rows hold that connection until they close,
// so the caller counts as holding one for as long as they are open. A cursor is one of this
// pool's three connection-holders - a transaction, an open cursor, and a connection taken
// with Acquire (a document room writer's, which holdRoom marks with HoldsConnection) - and work
// done inside the loop - a publish, a follower lookup, a write per row - is exactly the shape
// that wedges the pool.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.query(ctx, sql, args)
}

func (p *Pool) query(ctx context.Context, sql string, args []any) (pgx.Rows, error) {
	rows, err := p.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if !poolguard.Tracked(ctx) {
		return rows, nil
	}
	release := poolguard.Hold(ctx)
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
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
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
	if err := p.conn.CheckContext(ctx, "Acquire"); err != nil {
		return nil, err
	}
	return p.pgxFor(ctx).Acquire(ctx)
}

// AcquireFunc runs fn with a pooled connection.
func (p *Pool) AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error {
	if err := p.guard(ctx); err != nil {
		return err
	}
	if err := p.conn.CheckContext(ctx, "AcquireFunc"); err != nil {
		return err
	}
	return p.pgxFor(ctx).AcquireFunc(ctx, fn)
}

// AcquireAllIdle takes every idle connection the pool holds, and none where Acquire refuses one.
func (p *Pool) AcquireAllIdle(ctx context.Context) []*pgxpool.Conn {
	if err := p.guard(ctx); err != nil {
		return nil
	}
	if err := p.conn.CheckContext(ctx, "AcquireAllIdle"); err != nil {
		return nil
	}
	return p.pool.AcquireAllIdle(ctx)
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
	if err := p.conn.CheckContext(ctx, "CopyFrom"); err != nil {
		return 0, err
	}
	return p.pgxFor(ctx).CopyFrom(ctx, table, columns, source)
}

// SendBatch runs a batch on a pooled connection.
func (p *Pool) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := p.guard(ctx); err != nil {
		return pgx.FailedBatchResults(batch, err)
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

// Begin opens a transaction and marks the request as holding one. Under the context of a request
// whose client has ended it, the transaction's Rollback rolls back on a context of its own
// (Rollback), and its Commit answers CommitNotSentError after the same rollback, so the
// connection is kept; a write detached from the request (context.WithoutCancel), whose own
// context does not end, commits.
func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.BeginTx(ctx, pgx.TxOptions{})
}

// BeginTx opens a transaction with options and marks the request as holding one.
func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.BeginTx(ctx, options)
}

func (p *Pool) beginRouted(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	options = effectiveTransactionOptions(options)
	var committed func()
	if options.AccessMode != pgx.ReadOnly {
		var err error
		if committed, err = beforeWrite(ctx); err != nil {
			return nil, err
		}
	}
	if snapshot, ok := ctx.Value(snapshotKey{}).(string); ok {
		options.BeginQuery = beginSQL(options) + "; set transaction snapshot " + QuoteLiteral(snapshot)
	}
	source, _ := ctx.Value(transactionViewerSourceKey{}).(TransactionViewerSource)
	if p.request != nil {
		carried, _ := ctx.Value(scopeKey{}).(*scope)
		if carried == nil {
			return nil, ErrNoViewer
		}
		if !carried.system && (options.IsoLevel == pgx.RepeatableRead || options.IsoLevel == pgx.Serializable) {
			if source == nil && !carried.fixed {
				return nil, ErrNoTransactionViewer
			}
			if source != nil {
				return p.begin(ctx, &viewerSettings{PreparedViewer: closedViewer, form: p.request.form}, options, source, committed)
			}
		}
	}
	target, settings, err := p.route(ctx)
	if err != nil {
		return nil, err
	}
	if settings == nil {
		source = nil
	}
	return target.begin(ctx, settings, options, source, committed)
}

var closedViewer, _ = Prepare(Viewer{})

func effectiveTransactionOptions(options pgx.TxOptions) pgx.TxOptions {
	if options.BeginQuery == "" {
		return options
	}
	query := strings.Join(strings.Fields(strings.ToLower(options.BeginQuery)), " ")
	if strings.Contains(query, "repeatable read") {
		options.IsoLevel = pgx.RepeatableRead
	} else if strings.Contains(query, "serializable") {
		options.IsoLevel = pgx.Serializable
	}
	if strings.Contains(query, "read only") {
		options.AccessMode = pgx.ReadOnly
	}
	return options
}

func (p *Pool) begin(ctx context.Context, settings *viewerSettings, options pgx.TxOptions, source TransactionViewerSource, committed func()) (pgx.Tx, error) {
	tx, releaseConn, err := beginBounded(ctx, p.pgxFor(ctx), options, settings)
	if err != nil {
		return nil, err
	}
	tx = watchOpened(tx)
	var request *requestTx
	if settings != nil {
		request = &requestTx{Tx: tx}
		if settings.form == asRequestRole {
			request.role = &txRole{}
		}
		tx = request
	}
	readOnly := options.AccessMode == pgx.ReadOnly
	beforeCommit, waits := beforeCommitOf(ctx, readOnly), turnRequestOf(ctx)
	if readOnly {
		waits = nil
	}
	if poolguard.Tracked(ctx) || beforeCommit != nil || committed != nil || accesslog.RouteOf(ctx) != "" || releaseConn != nil || waits != nil {
		tx = &trackedTx{Tx: tx, release: poolguard.Hold(ctx), beforeCommit: beforeCommit, committed: committed, releaseConn: releaseConn, request: waits}
	}
	if source != nil {
		viewerContext, viewer, err := source(ctx, tx, options)
		if err == nil && viewerContext == nil {
			err = errors.New("store: the transaction viewer source returned no context")
		}
		if err == nil && viewer == nil {
			err = ErrNoViewer
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			err = viewerContext.Err()
		}
		if err == nil && (settings.PreparedViewer == closedViewer || viewer != settings.PreparedViewer) {
			started := time.Now()
			err = installViewer(ctx, tx, &viewerSettings{PreparedViewer: viewer, form: settings.form})
			accesslog.TimingOf(ctx).AddAccessCheck(time.Since(started))
		}
		if err != nil {
			rollbackBounded(ctx, tx)
			return nil, fmt.Errorf("store: resolve the transaction viewer: %w", err)
		}
		request.viewerContext = viewerContext
	}
	if settings != nil {
		if err := observeRequestViewer(ctx, tx, beginSQL(options)); err != nil {
			rollbackBounded(ctx, tx)
			return nil, err
		}
	}
	return tx, nil
}

type snapshotKey struct{}

// BeginReadBeside opens a read-only transaction in the snapshot that another transaction exported
// (pg_export_snapshot) and still holds open. The BEGIN itself takes the snapshot, since PostgreSQL
// refuses it once the transaction has read, and a reader's viewer is read first. It takes only a
// connection that is free at once: where it would wait for one or open one, it answers ErrAcquireWait
// or the end of acquireCtx.
func (p *Pool) BeginReadBeside(ctx, acquireCtx context.Context, snapshot string) (pgx.Tx, error) {
	return p.BeginTxWithAcquireBound(context.WithValue(ctx, snapshotKey{}, snapshot), acquireCtx,
		pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
}

// ErrAcquireWait reports that the pool waited for capacity or made a connection.
var ErrAcquireWait = errors.New("pool acquisition waited or created a connection")

type acquireBoundKey struct{}

// BeginTxWithAcquireBound waits for a connection with acquireCtx and opens the
// transaction with ctx. A pool wait releases the connection without beginning.
func (p *Pool) BeginTxWithAcquireBound(ctx, acquireCtx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.BeginTx(context.WithValue(ctx, acquireBoundKey{}, acquireCtx), options)
}

func beginBounded(ctx context.Context, pool *pgxpool.Pool, options pgx.TxOptions, settings *viewerSettings) (pgx.Tx, func(), error) {
	acquireCtx, _ := ctx.Value(acquireBoundKey{}).(context.Context)
	if acquireCtx == nil {
		tx, err := beginOn(ctx, pool, options, settings)
		return tx, nil, err
	}
	return beginWithinAcquireBound(ctx, acquireCtx, pool, settings.begins(options))
}

func beginWithinAcquireBound(ctx, acquireCtx context.Context, pool *pgxpool.Pool, options pgx.TxOptions) (pgx.Tx, func(), error) {
	waited := pool.Stat().EmptyAcquireCount()
	conn, err := pool.Acquire(acquireCtx)
	if err != nil {
		return nil, nil, err
	}
	release := conn.Release
	defer func() {
		if release != nil {
			release()
		}
	}()
	if err := acquireCtx.Err(); err != nil {
		return nil, nil, err
	}
	// The counter also includes other callers. Refresh when any wait overlaps
	// this acquisition. Health pings and scheduling delays do not increment it.
	if pool.Stat().EmptyAcquireCount() != waited {
		return nil, nil, ErrAcquireWait
	}
	tx, err := conn.BeginTx(ctx, options)
	if err != nil {
		return nil, nil, err
	}
	release = nil
	return tx, conn.Release, nil
}

// BeforeCommit is a step a transaction takes just before COMMIT, inside that transaction.
// An error rolls the transaction back, and Commit returns that error.
// What a step writes commits with the transaction's own writes or not at all. A request's context
// holds steps in four slots, which a transaction takes in this order: the Legion fence's
// (WithFenceStep), the request-write steps (WithBeforeRequestWriteCommit), the write check's
// (WithBeforeWriteCommit), which a read-only transaction does not take, and the ordinary steps
// (WithBeforeCommit), the keyed layer's commit mark among them. The fence's and the request-write
// steps can wait for a lock, and the write check judges what ended during those waits, so it
// follows them. A ReadSnapshot takes none of them.
// After an error no COMMIT is sent and no later step runs, and Commit returns the error wrapped in
// a *BeforeCommitError.
type BeforeCommit func(ctx context.Context, tx pgx.Tx) error

// BeforeCommitError is the failure of a transaction's BeforeCommit step: the transaction rolled
// back and its COMMIT was never sent, so nothing it wrote is stored. Err is the step's own failure,
// which errors.Is and errors.As reach and whose message it keeps. A step the caller's deadline
// ended is still a COMMIT that never ran, though pgx reports the step's statement as sent. A caller
// that must tell a write that may have landed from one that did not asks CommitStoredNothing.
type BeforeCommitError struct {
	Err error
}

func (e *BeforeCommitError) Error() string { return e.Err.Error() }

func (e *BeforeCommitError) Unwrap() error { return e.Err }

// CommitNotSentError proves COMMIT was not sent, so none of the transaction's writes can commit.
// Err retains the cause and its message for callers that also handle cancellation.
type CommitNotSentError struct {
	Err error
}

func (e *CommitNotSentError) Error() string { return e.Err.Error() }

func (e *CommitNotSentError) Unwrap() error { return e.Err }

// CommitStoredNothing reports whether a Commit error proves that nothing of its transaction is
// stored: COMMIT was never sent, or PostgreSQL answered it with an ERROR that can only come before it
// records the commit: a deferred constraint or trigger that refuses the transaction, a serialization
// failure, a deadlock, a lock_timeout or a cancel. A cancel proves it only because Commit answers no
// error once PostgreSQL has answered COMMIT, since PostgreSQL can raise one after that answer. Every
// other error leaves the outcome unknown, since this list names only errors that are known to come
// before the commit's record: a session ended while it waits for a synchronous standby has committed
// already, and a cancellation without PostgreSQL's answer says nothing.
// Use it only on an error of Commit, or of a COMMIT whose tag was read the same way (AnsweredCommit),
// not on an arbitrary statement error, whose transaction can still commit. The proof does not
// authorize a retry.
func CommitStoredNothing(err error) bool {
	var notSent *CommitNotSentError
	var stepFailed *BeforeCommitError
	if errors.As(err, &notSent) || errors.As(err, &stepFailed) || pgconn.SafeToRetry(err) {
		return true
	}
	state := ReadSQLState(err)
	refused := state.PgError()
	return refused != nil && refused.SeverityUnlocalized == "ERROR" &&
		(state.IntegrityConstraintViolation() || state.TransactionRollback() || state.ObjectNotInPrerequisiteState() ||
			pgerrcode.IsPLpgSQLError(refused.Code) || state.Is(pgerrcode.QueryCanceled))
}

type beforeCommitKey struct{}
type beforeRequestWriteCommitKey struct{}

func beforeCommitOf(ctx context.Context, readOnly bool) BeforeCommit {
	ordinary, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	requestWrite, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	steps := ordinary
	if !readOnly {
		steps = chainBeforeCommit(writeCheckOf(ctx).commit, steps)
	}
	return chainBeforeCommit(FenceStepOf(ctx), chainBeforeCommit(requestWrite, steps))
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

// WithBeforeRequestWriteCommit adds a step on every transaction a store.Pool opens under ctx or a
// context derived from it, but a ReadSnapshot, before the write check's and the ordinary steps.
// Steps in this slot run in installation order. A side record of the request must omit them with
// WithoutBeforeCommit, which omits the key's commit mark too: a record that marks the key would
// have a repeat told that the write landed.
func WithBeforeRequestWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, chainBeforeCommit(earlier, step))
}

// WithoutRequestWriteCommit leaves ordinary before-commit steps on a side effect's context.
// It leaves the fence's step (WithFenceStep) too.
func WithoutRequestWriteCommit(ctx context.Context) context.Context {
	ctx = WithBeforeWrite(ctx, nil)
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, BeforeCommit(nil))
}

// WithBeforeCommit returns ctx carrying step, which every transaction this pool opens under ctx,
// or a context derived from it, takes before it commits (BeforeCommit), but a ReadSnapshot, which
// is read-only and takes none. A keyed write marks its Idempotency-Key committed this way, in the
// transaction of the write itself (api/request_keys.go).
// A step already on ctx stays: it runs first, then step, and the first error ends the commit, so
// a layer that installs its step inside another's keeps both. A transaction already failed when
// its caller commits it skips the steps: pgx answers that commit with its own rollback error, as
// it would without one.
func WithBeforeCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	step = chainBeforeCommit(earlier, step)
	return context.WithValue(ctx, beforeCommitKey{}, step)
}

// WithoutBeforeCommit returns ctx with both request-write and ordinary steps taken off, for a
// transaction that writes none of the request's own work, and whose commit leaves the limit on the
// request's waits for its turn in force (WithTurnRequest). Where such a transaction commits before
// the request's write, a crash between the two must leave the key for the repeat to run rather
// than answer it KEY_COMMITTED for a write nobody made. The writing check's events log opens the
// transaction of each row with it (Store.InsertWritingCheckEvent): the row is the check's record
// of the request's write and no part of that write, so its transaction must not take the step
// that marks the request's key committed.
// The records of a write's related checks and suggestions (api's insertRelatedChecks and
// persistSuggestions), of a going run's posts and of each search (api's ExecRecord) take it too.
// It leaves the fence's step (WithFenceStep): the records' transactions still commit for the
// request, so a daemon write's transaction of each kind checks the Legion fence before it commits.
// The writing-check log uses a detached context without the request's fence.
func WithoutBeforeCommit(ctx context.Context) context.Context {
	return context.WithValue(WithoutRequestWriteCommit(WithoutTurnRequest(ctx)), beforeCommitKey{}, BeforeCommit(nil))
}

type commitCheckKey struct{}

// WithCommitCheck returns ctx carrying check for the one Commit that ctx is given to. The pool's
// transaction calls it after every BeforeCommit step, with only the database's COMMIT left to send,
// since a step runs statements and what check compares can change while they run. An error rolls the
// transaction back, and Commit returns it as a *BeforeCommitError. A transaction opened with no
// BeforeCommit step on a context the pool does not track makes no such call: nothing runs between
// its Commit and the database's, so its caller's own check there is already the last.
func WithCommitCheck(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, commitCheckKey{}, check)
}

type trackedTx struct {
	pgx.Tx
	release      func()
	beforeCommit BeforeCommit
	committed    func()
	releaseConn  func()
	request      *turnRequest
	ended        bool
}

func (t *trackedTx) Commit(ctx context.Context) error {
	if t.ended {
		return t.Tx.Commit(ctx)
	}
	defer t.end()
	if accesslog.ClientEnded(ctx) {
		_ = Rollback(ctx, t.Tx)
		return &CommitNotSentError{Err: ctx.Err()}
	}
	if t.beforeCommit != nil && t.Tx.Conn().PgConn().TxStatus() == 'T' {
		if err := t.beforeCommit(ctx, t.Tx); err != nil {
			_ = Rollback(ctx, t.Tx)
			return &BeforeCommitError{Err: err}
		}
	}
	if check, held := ctx.Value(commitCheckKey{}).(func() error); held {
		if err := check(); err != nil {
			_ = Rollback(ctx, t.Tx)
			return &BeforeCommitError{Err: err}
		}
	}
	err := Commit(ctx, t.Tx)
	if t.request != nil && !storedNothing(err) {
		t.request.noteCommit()
	}
	if err == nil && t.committed != nil {
		t.committed()
	}
	return err
}

func storedNothing(err error) bool {
	return CommitStoredNothing(err) || errors.Is(err, pgx.ErrTxCommitRollback)
}

func (t *trackedTx) Unwrapped() pgx.Tx { return t.Tx }

func (t *trackedTx) Rollback(ctx context.Context) error {
	defer t.end()
	return Rollback(ctx, t.Tx)
}

func (t *trackedTx) end() {
	t.ended = true
	if t.release != nil {
		t.release()
	}
	if t.releaseConn != nil {
		t.releaseConn()
		t.releaseConn = nil
	}
}
