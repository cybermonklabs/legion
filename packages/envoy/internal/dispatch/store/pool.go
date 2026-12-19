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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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

// Pool is a Dispatch connection pool: the request pool store.Open opens, or one of the pools of
// its own that it wraps (Background, Live, Settlements, Outbox, TextTrees). Every way it hands out
// a connection refuses one asked for while the caller already holds one; see
// poolguard.ErrNestedAcquire. The pgx pool is private so no caller can reach past the refusal.
//
// Under a context that carries a cut (asof.WithCut), the pool binds each statement that it
// sends to the cut (asof.Bind) before it sends it: a statement of Query, QueryRow, Exec or
// SendBatch, and each statement of a transaction that Begin or BeginTx opens and of its
// savepoints. Each of them runs in a read-only transaction, so the database refuses a write that
// Bind cannot see, such as a read that calls nextval: a transaction that Begin or BeginTx opens is
// read-only, and a statement of Query, QueryRow or Exec, and a batch, run in a read-only
// transaction of their own (pool_cut.go says what that costs). A statement that Bind refuses is
// not sent, and the call returns the refusal. The pool refuses a connection that it hands out
// (Acquire, AcquireFunc, Listener, Dedicated) and a copy (RefusedAtCutError). The separate pools
// that Rooms, RoomAppends, Compaction and Horizon hand out check no cut: a statement sent through
// one of them goes as the caller wrote it. Under a context with no cut, the pool sends each
// statement as the caller wrote it.
type Pool struct {
	pool *pgxpool.Pool
	// name is the pool's name (RequestsPool, BackgroundPool, ...), which its connections carry in
	// application_name and its busy errors carry (ErrPoolBusy); acquire is the acquire tracer
	// configurePool set on its configuration, nil for a pool opened without one.
	name    string
	acquire *acquireTracer
	// mu guards each separate pool's creation against this pool's close: one lock, so a
	// caller that loses the race is told the pool is closed rather than opening one nothing
	// will ever close.
	mu          sync.Mutex
	rooms       *pgxpool.Pool
	roomAppends *pgxpool.Pool
	health      *pgxpool.Pool
	listen      *pgxpool.Pool
	// wrapper marks a separate pool wrapped for its callers (wrap: Background, Live, Settlements,
	// Outbox, TextTrees), which opens no pool of its own (ErrNotRootPool).
	wrapper bool
	leases  *pgxpool.Pool
	// leaseCallers is the registry Leases hands out, holding the reservations of the lease
	// pool above: one registry per pool, so every caller's reservation is counted together.
	leaseCallers *LeaseCallers
	leaseExit    time.Time
	outbox       *pgxpool.Pool
	compaction   *pgxpool.Pool
	textTrees    *pgxpool.Pool
	horizon      *pgxpool.Pool
	background   *pgxpool.Pool
	live         *pgxpool.Pool
	settlements  *pgxpool.Pool
	// acquireBounds is each pool's acquire bound a test set before the pool opened
	// (SetAcquireBoundForTest), in place of defaultAcquireBound.
	acquireBounds map[string]time.Duration
	// sizes is what Sizes answers.
	sizes PoolSizes
	// closed refuses every separate pool but the health probe's from the moment Close begins
	// (separate); healthClosed refuses that one too, once Close has closed every other pool
	// (healthPool).
	closed       bool
	healthClosed bool
}

// NewPool wraps an open pgx pool, whose separate pools open at production's sizes. Its name and
// acquire tracer are the ones configurePool set on the pool's configuration; a pool opened without
// them is the request pool, unbounded.
func NewPool(pool *pgxpool.Pool) *Pool {
	acquire := acquireTracerOf(pool.Config().ConnConfig.Tracer)
	name := RequestsPool
	if acquire != nil {
		name = acquire.name
	}
	return &Pool{pool: pool, name: name, acquire: acquire, sizes: productionPoolSizes}
}

// Sizes is how many connections each pool PoolSizes names may hold: production's, unless a test
// process's connection budget scaled them (WithPoolBudget). On a Pool NewPool wraps, Outbox's and
// TextTrees' among them, it is productionPoolSizes whatever the wrapped pool holds, so it states no
// wrapper's own limit.
func (p *Pool) Sizes() PoolSizes { return p.sizes }

// SharedPoolSize bounds the request pool, deliberately and in code. pgx's default,
// max(4, NumCPU), is four on production's one Fargate task at cpu="512", and a connection per
// blocked writer is all it takes to starve everything else: with four writers parked on one
// issue's row lock, a read of an unrelated issue waited the whole seventeen seconds the lock
// was held, where sixteen connections served 3,853 such reads at a four-millisecond median.
// The ceiling is picked here rather than derived from the task's CPU allotment or read out of
// the DSN another repository's URL builder writes. A request takes a connection per statement one
// after another (an issue read takes two batches), so under ~240 agent requests a minute sixteen
// were held by the API and every other request waited seconds for one.
//
// The background loops, the live-update readers and the document settlements have pools of their
// own (Background, Live, Settlements), whose connections are SharedPoolSize's share of the budget
// given up to them: under load a request never queues behind one of their statements for a
// connection, nor they behind a request's. With the lease pool's two spare connections
// (leaseSpareConnections) they take the sixteen connections the request pool gives up, so the
// budget (ConnectionsPerProcess) is what it was before the pools were partitioned.
//
// The database bounds it from above. Dispatch's database is the gcp:Dispatch
// component's Cloud SQL Postgres instance, whose default max_connections follows its tier's
// memory (https://cloud.google.com/sql/docs/postgres/flags, max_connections), and every server
// pod opens up to ConnectionsPerProcess. During a roll, every pod that holds connections (the
// replicas, the surge pod and pods still terminating, for up to their grace period) times that
// sum must fit in max_connections less PostgreSQL's 3 superuser-reserved slots, so raising a pool
// or the pod count is checked against it: read SHOW max_connections on the instance before
// raising either. A new pool, or a new permanent Listener caller, goes into
// ConnectionsPerProcess with it.
const SharedPoolSize = 48

// RoomsPoolSize bounds the connections document loads use. Loading takes no lock and always
// finishes, so one is enough for the pool to be deadlock-free; a few let cold rooms load
// concurrently. Measured on the real server, eight cold rooms loading at once are no faster at
// eight connections than at one, so this is small on purpose.
const RoomsPoolSize = 4

// roomsApplicationName is how a connection of the rooms pool (Pool.Rooms) names itself in
// pg_stat_activity, so a reader of the database's sessions can tell a document load from a request.
const roomsApplicationName = "dispatch-rooms"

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
// settlements, live writes and the other withRoomLock callers take theirs where they always have,
// so every holder of a lock a batch can wait on finishes without one of these connections.
const roomAppendsPoolSize = 8

// roomAppendsApplicationName is how a connection of the room-appends pool (Pool.RoomAppends) names
// itself in pg_stat_activity.
const roomAppendsApplicationName = "dispatch-room-appends"

// healthPoolSize bounds the connections the health probe uses. The probe answers one question -
// is Postgres reachable, and at which schema - and asks it on a connection nothing else can take,
// so one is not a ration but the whole design.
const healthPoolSize = 1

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

// ErrNotRootPool is a separate pool asked of a pool that is itself one of them, wrapped for its
// callers (Background, Live, Settlements, Outbox, TextTrees): only the pool Open returns opens,
// records and closes the separate pools. The background pool asked for itself is no such ask:
// Background answers it.
var ErrNotRootPool = errors.New("a separate pool opens no pool of its own: ask the pool Open returned")

// Rooms is where a document load takes its connection. A load runs while the request that
// triggered it holds an open transaction on this pool - it happens when an anchored write
// stamps its mark in a room nobody has opened yet - and it is deliberately not part of that
// transaction, because the loaded room outlives the request and must not roll back with it. A
// second connection from the shared pool is exactly what deadlocks it (poolguard.ErrNestedAcquire), so
// the loads have their own, opened on demand and closed with this pool: one per store, not one
// per caller who wants to read a document.
func (p *Pool) Rooms() (*pgxpool.Pool, error) {
	return p.separate(&p.rooms, p.sizes.Rooms, RoomsPool, "document rooms", nil)
}

// RoomAppends is where a document room stores its browser updates: a batch of one room's queued
// updates takes a connection here, holds it and the document's advisory lock for one transaction,
// and gives it back (roomAppendsPoolSize says why that cannot deadlock). On a pool of their own
// the appends wait for no request and hold no connection a request could use, and a request
// waits for none of them.
func (p *Pool) RoomAppends() (*pgxpool.Pool, error) {
	return p.separate(&p.roomAppends, p.sizes.RoomAppends, RoomAppendsPool, "document room appends", nil)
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
	return readSchemaVersion(ctx, health)
}

// HealthyWithin is Healthy with a bound the caller names, for the one caller whose read is not
// the serving process's: it reads the highest schema migration Postgres has applied, within
// bound, on a connection of a pool nothing else uses, and an error means the database did not
// answer. healthProbeTimeout is argued for a warm process - /healthz runs every few seconds on a
// connection this pool already holds open - and it must stay tight, because the probers that
// read a slow answer as a dead process are tighter still. The boot's one probe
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
	return readSchemaVersion(ctx, health)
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

// listenerPoolSize bounds the pool Listener and Dedicated take their connections from. Five
// connections dial through it - the delivery hub's and the event stream relay's listeners, each
// held only while something subscribes to them, the events outbox's listener, the process's shared
// listener hub (pglisten.Hub, on which the document rooms' room sync and cmd/dispatch's woken
// background loops are registered, one connection for all of their channels) and the document
// rooms' NOTIFY sender - and a sixth, the
// test hooks' (api/test_hooks_fanout.go), under DISPATCH_TEST_HOOKS alone, which production never
// sets. Each connection is hijacked as soon as it is opened, so it leaves with its caller and the
// pool holds none between dials: what one bounds is dials in flight, not connections held. A
// caller redialling while another dials waits that dial out, which is what a loop that dials and
// then waits for notifications for the life of the process can afford, and what the sender's
// first send after a failure can afford too.
const listenerPoolSize = 1

// Listener returns one connection of its own for LISTEN, from a one-connection pool opened from the
// shared pool's configuration and hijacked, so it holds no shared connection. The caller closes it.
// The events outbox (outbox/lease.go) holds one for the life of the process, as does the test
// hooks' fan-out (api/test_hooks_fanout.go) under DISPATCH_TEST_HOOKS; the delivery hub
// (api/delivery_live_hub.go) and the event stream relay (api/event_stream_relay.go) each hold one
// while something subscribes to them, and close it when the last subscriber leaves. A connection
// of the shared pool held that long would be one fewer for every request, and a LISTEN on a
// pooled connection would end when the pool recycled it.
func (p *Pool) Listener(ctx context.Context) (*pgx.Conn, error) {
	if err := refuseAtCut(ctx, "Listener"); err != nil {
		return nil, err
	}
	listen, err := p.separate(&p.listen, listenerPoolSize, ListenPool, "listener", nil)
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
// shared pool's transactions may use one. Two such connections are held per process: the shared
// listener hub that cmd/dispatch dials, whose name is how every Dispatch process reads which
// processes are listening (docs.ListenerApplicationPrefix), and the document rooms' NOTIFY sender
// (docs/room_sync.go), which a request inside a transaction sends through.
func (p *Pool) Dedicated(ctx context.Context, applicationName string) (*pgx.Conn, error) {
	if err := refuseAtCut(ctx, "Dedicated"); err != nil {
		return nil, err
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
// (duty.Hold: the two delivery intakes' and the Legion state intake's) and the keyword fill's hold
// are taken on, and the keyword fill's batches run on. The requirement is one connection per
// caller that can be using one at the same moment, and it is a caller and not a lease or a hold
// that needs one.
//
// Exclusive takes its connection before it learns whether the lease is held, so a pass that skips
// because the other process holds the lease holds a connection for that round trip too.
// Twenty-seven names are leased. The fourteen timer loops also record each pass in duty_passes
// (migration 0115), in a row per lease and period:
//   - delivery-reconcile: the delivery reconcile.
//   - architecture-import: the architecture import.
//   - webhook-redelivery: the GitHub webhook redelivery sweep.
//   - ci-reconcile: the CI reconcile pass (cireconcile.Lease), beside the redelivery sweep in
//     what it recovers.
//   - document-compaction: the hourly document compaction sweep
//     (docs.Service.RunCompactionSweep), first tick at start, with or without NATS.
//   - block-index: the block-index reconciliation.
//   - refs-forms-result: the reference forms drain (docs.RefsFormsLease), at the block index's
//     pace, on a goroutine of its own, one lease for its four queues and one pass of each active
//     queue per tick.
//   - search-term-stats: the term-statistics refresh.
//   - issue-ask-repair: the repair of closed and reopened issues' asks (api.RunIssueAskRepair).
//   - suggestion-outcomes: the keyed writes' maintenance sweep (api.RunMaintenanceSweep).
//   - settlement-resumption: the document settlement resumption
//     (docs.Service.RunSettlementResumption).
//   - server-processes: the server process registry's prune (processes.RunPrune).
//   - text-tree-fill: the display tree fill (texttreefill.Run, texttreefill.fillLease).
//   - hnsw-freeze: the HNSW freeze (hnswfreeze.Lease).
//
// The three leased woken loops bring those loops' names to seventeen:
//   - reference-excerpts: the reference-excerpt reconciliation.
//   - edit-notices: the edit-notice sweep.
//   - legion-facts: the per-issue Legion facts (legionfacts.Lease), a pass on each of its three feeds' wakes,
//     one PassRetry after a pass that failed and one soon after a pass whose safe horizon held an
//     event back.
//
// The other leased names are:
//   - ci-verify: the CI verify loop (cireconcile.VerifyLease), taken only by a pass that lists a
//     request to answer, beside a reconcile pass that holds its own for minutes.
//   - delivery-consumer-delivery-events, delivery-consumer-delivery-jobs and
//     delivery-consumer-legion-state-events: one per durable for its intake's take-over
//     (delivery.consumerLease), the two delivery durables and the Legion state intake's
//     legion-state-events.
//   - embeddings-project-key-fill: the embeddings project_key fill
//     (api.RunEmbeddingProjectKeyFill).
//   - meaning-vectors-fill: the meaning vector fill (api.RunMeaningVectorsFill).
//   - search-items-fill: the search items fill (api.RunSearchItemsFill).
//   - parent-status-fix: the boot's one-time fix of parents' statuses
//     (api.RunParentStatusFixAtBoot).
//   - merge-window-reconcile: the merge window reconcile (delivery.WindowReconcile).
//   - merge-window: the merge window's evaluator (mergewindow.Run).
//
// Each name has one caller; each intake takes its own durable's name from its own goroutine,
// so each of them can be inside Exclusive at once.
// The embeddings, meaning vector and search items fills are not loops of a cadence: each runs
// until its progress row reads done. Each holds a connection for its pass and retries after a
// failed or skipped pass; the meaning fill can pause while an operator takes a backup. Each
// connection goes back once its pass is done, so each fill is counted like any other caller.
// The search items worker (api.RunSearchItemsWorker) is not among them: it takes no
// lease, since the transaction lock each of its batches and each of the fill's batches takes
// serialises them by itself. Nor is the suggestion outcome sweep: it takes no lease, since the
// cursor row each of its pages holds for update serialises two processes by itself
// (api/suggestion_outcomes.go).
//
// The check states settler (api's runCheckStates) is one caller too, with leases of a name per
// issue rather than one name: each settle of an issue holds that issue's lease
// (check-states:<issue>) on a connection of this pool while its computation reads through the
// shared pool, which a connection of the shared pool held that long could not do
// (ErrNestedAcquire). Its passes run one at a time on its one goroutine, the pass after each LISTEN
// of the process's hub that settles a mark whose notification no process received among them, so
// one connection serves it.
//
// Each of the three intakes also holds its durable's hold, whose every statement is one statement
// on a connection of this pool for that statement alone. Two can be in flight per intake at once:
// the hold's renewal goroutine (duty.Hold's renew, every 5 s, each bounded by the renew interval),
// and the intake's own goroutine (duty.HoldToken, duty.TryHold, SetToken, Release, one at a time),
// whose SetToken runs inside the take-over and so needs a connection beside the one its lease is
// held on. That is six more callers.
//
// The keyword fill (textversions.Run) holds a hold of its own, search-text-versions-fill, for as
// long as its process fills the keyword table. Its own goroutine takes and releases the hold and
// runs the fill's batches and reads on this pool, one statement or one batch's transaction at a
// time, and the hold's renewal goroutine renews it beside them, so a renewal never waits behind a
// batch: that is two more callers (textversions.ReserveLeases).
//
// The lease pool holds exactly one connection per such caller (leaseCallerConnections) and two
// spare (leaseSpareConnections). A renewal that waited for a connection behind a compaction pass,
// which holds its lease for minutes, would see its hold reported lost at the loss deadline and the
// durable's delivery stop, so the next caller added here - a leased loop, or another hold - takes a
// connection of its own in this count. The two spare connections are for what holds one without
// being a reserved caller's statement: pgxpool's own health check and lifetime expiry, and a
// caller's connection that its context's end closed and pgxpool has not yet dialled again, so no
// caller waits for one of them to give its connection back. They cannot come from the request
// pool: a lease is held for the whole pass, which is minutes for the compaction, and the request
// pool's SharedPoolSize connections are what every request reads through. The document
// compaction holds only its lease here: each document it compacts reads and writes on the
// compaction pool (Pool.Compaction).
//
// The Legion state intake (legion.Intake) is three of those callers - its durable's consumer
// lease, its hold's statements and its hold's renewal (legion.ReserveLeases) - the keyword fill's
// hold two more, the CI verify loop one more, R25's boot fix one more, the reference forms drain
// one more, the per-issue Legion facts one more, the merge window reconcile one more, the merge
// window's evaluator one more, the search items fill one more, the meaning vector fill one more,
// the check states settler one more and the HNSW freeze one more. The HNSW freeze also opens one
// direct work connection (HNSWFreezeConnections), so a serving process opens at most 128
// connections (ConnectionsPerProcess), with the lease pool's two spare connections taken from the
// request pool's share (SharedPoolSize). Three such processes need 384 connections against the
// Dispatch deployment's configured 800. A tier with max_connections=500 and three reserved slots
// admits three processes at that ceiling, not four: 4*128=512 exceeds 497. A tier with 800 admits
// six (768 of 797), not seven. Count serving, surge and terminating pods and other clients
// together, and read SHOW max_connections before changing a deployment's replica or roll limits.
//
// Nothing counts the callers by hand. Each of them reserves one of these connections by name
// before the server starts any of its loops, whether or not this configuration runs that loop
// (LeaseCallers.For, cmd/dispatch/startup_leases.go), and the server refuses to serve unless the
// reservations are exactly leaseCallerConnections (LeaseCallers.Complete). So a leased loop or a hold
// added without a connection here, and a connection added here without a caller, stops the
// process at its start rather than leaving a renewal to wait behind a pass that runs for
// minutes.
//
// The check sees only callers that reserve a name. For hands every name the same pool, so a
// goroutine added inside a caller that has reserved already, and one reservation passed to a
// second consumer, take a connection nothing counted, and the count still matches: each caller
// that can hold a connection while another does needs a reservation of its own.
const leaseCallerConnections = 36

// leaseSpareConnections is the lease pool's connections beyond its callers'
// (leaseCallerConnections), for what holds one without being a reserved caller's statement.
const leaseSpareConnections = 2

// LeasePoolSize bounds the lease pool: one connection per caller and two spare.
const LeasePoolSize = leaseCallerConnections + leaseSpareConnections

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
// The pool itself is not handed out: a caller reaches a connection only through the reservation
// it takes by name (For), which is what ties LeasePoolSize to the callers the process really
// wires. Every call returns the one registry this pool keeps, so every caller counts in the same
// place.
func (p *Pool) Leases() (*LeaseCallers, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if p.leaseCallers == nil {
		leases, err := p.openSeparateLocked(&p.leases, p.sizes.Leases, LeasesPool, "loop leases", nil)
		if err != nil {
			return nil, err
		}
		p.leaseCallers = &LeaseCallers{pool: LeasePool{pool: leases}}
	}
	return p.leaseCallers, nil
}

// LeaseCallers is the lease pool handed out as reservations, one per caller that can be inside a
// lease or a hold statement at the same moment. LeasePoolSize is one connection per such caller,
// and a reservation is how a caller says it is one of them.
//
// What it counts is the reservations taken, not the goroutines that use them: For hands every
// name the same pool, so a caller that reserves once and then runs a second goroutine on the
// reservation, and a reservation passed to a second consumer, are both outside what Complete can
// see.
type LeaseCallers struct {
	pool LeasePool
	// mu guards the reserved names: the server takes them one at a time from the goroutine
	// that wires it, and a caller reserving from a goroutine of its own must not be lost from
	// the count.
	mu       sync.Mutex
	reserved []string
}

// For reserves a connection of the lease pool for name and returns the pool it comes from.
// Each caller that can hold a connection while another does reserves its own name. The pool
// tracks callbacks run under duty.Exclusive so serving shutdown can stop waiting for them.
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
// connection short of a caller is one the process counts (ConnectionsPerProcess) and nothing
// uses: the pool sets no minimum and dials only on an acquire, so that connection is never
// opened. It holds the callers to leaseCallerConnections, production's count, in a test process
// whose connection budget opened the pool smaller (ScaledPoolSizes) too: what it checks is the
// wiring a deployment runs, and that process's callers take turns at the connections its budget
// left them.
func (c *LeaseCallers) Complete() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reserved) == leaseCallerConnections {
		return nil
	}
	return fmt.Errorf("%d callers reserved a connection of the lease pool and it holds one for %d callers and %d spare: it holds one connection per caller that can be inside a lease or a hold statement at the same moment, so a caller added here is a connection added in store.leaseCallerConnections; reserved: %s",
		len(c.reserved), leaseCallerConnections, leaseSpareConnections, strings.Join(c.reserved, ", "))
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

// outboxPoolSize bounds the pool the events outbox reads and records events through, and takes
// and renews its publisher hold on (duty.Hold). The outbox's scan is one goroutine that runs one
// statement at a time and closes each cursor before its next statement, and the hold's renewal
// runs beside it on a goroutine of its own, so two connections are every connection it can use: a
// renewal never waits behind a batch's statement, which may take up to the five seconds a batch's
// record is allowed, five times the hold's one second between renewals.
const outboxPoolSize = 2

// registryPoolSize bounds the pool a server process opens to register and stamp its own row.
// The pool is separate from the shared pool but counts toward ConnectionsPerProcess.
const registryPoolSize = 1

// RegistryPoolSize returns the maximum number of connections in the server process registry's pool.
func RegistryPoolSize() int32 { return registryPoolSize }

// listenerConnections is how many connections the listener pool dials and hands off at once in
// production: the events outbox's LISTEN on dispatch_events and dispatch_duty_holds
// (outbox/lease.go) and the document rooms' two (Dedicated) - the shared listener hub that room
// sync and cmd/dispatch's woken background loops are registered on, and the NOTIFY sender, which
// opens at the first send and then stays open - each held for the life of the process, and the
// delivery hub's and the event stream relay's, each held only while something subscribes to them.
// A process nobody streams from and no Delivery page is open on holds three of the five; the
// count is what it may hold at once, which is why it is no longer named for permanence. The
// outbox's LISTEN is its own rather than a registration on the hub, as the delivery hub's and the
// relay's are: cmd/dispatch builds the outbox only with NATS, and the LISTEN starts and stops
// inside outbox.Outbox.Run, while the hub takes no registration once it runs. The test hooks'
// fan-out (api/test_hooks_fanout.go) holds a sixth under DISPATCH_TEST_HOOKS alone, which
// production never sets, so it is not counted here.
const listenerConnections = 5

// HNSWFreezeConnections counts the one direct per-pass connection on which hnswfreeze
// reads the catalog and vacuums heaps. It is separate from both the lease and request pools,
// and remains one connection at every test budget.
const HNSWFreezeConnections = 1

// ConnectionsPerProcess is the most connections one Dispatch server process opens to Postgres at
// production's pool sizes, which every deployment runs: every pool's size - the shared, rooms,
// room-appends, health, lease, outbox, compaction and display-tree-fill pools, the registry's own
// pool (processes.Register) and the event horizon's (Horizon) - plus the direct HNSW freeze
// connection and one per listener it may hold at once. The listener pool dials and hands off
// those connections rather than holding them. A budgeted test process opens at most its budget.
const ConnectionsPerProcess = SharedPoolSize + backgroundPoolSize + livePoolSize + settlementsPoolSize + RoomsPoolSize + roomAppendsPoolSize + healthPoolSize + LeasePoolSize + outboxPoolSize + compactionPoolSize + textTreePoolSize + registryPoolSize + horizonPoolSize + listenerConnections + HNSWFreezeConnections

// PoolSizes is how many connections each of a Dispatch process's own pools may hold: the shared
// pool and the separate pools Pool opens on demand. Only a test process given a connection budget
// runs smaller sizes than productionPoolSizes (WithPoolBudget, ScaledPoolSizes), so that the
// Dispatch processes a test suite starts fit a test server too small for production's. The health
// probe's and the registry's pools, the HNSW freeze's direct connection and the listener
// connections are the same whatever the budget (unscaledConnections), so none of them is here.
type PoolSizes struct {
	Shared      int32
	Background  int32
	Live        int32
	Settlements int32
	Rooms       int32
	RoomAppends int32
	Leases      int32
	Outbox      int32
	Compaction  int32
	TextTrees   int32
	Horizon     int32
}

// productionPoolSizes is every pool at its constant: what Open and NewPool give, and so what every
// deployment runs.
var productionPoolSizes = PoolSizes{
	Shared: SharedPoolSize, Background: backgroundPoolSize, Live: livePoolSize, Settlements: settlementsPoolSize,
	Rooms: RoomsPoolSize, RoomAppends: roomAppendsPoolSize, Leases: LeasePoolSize,
	Outbox: outboxPoolSize, Compaction: compactionPoolSize, TextTrees: textTreePoolSize, Horizon: horizonPoolSize,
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
//     fourth. Every other caller holds one at a time.
//   - Outbox, 1: the scan and the hold's renewal take turns. Production's second connection is
//     what keeps a renewal from waiting behind a batch's statement (outboxPoolSize).
//   - Compaction, 1: one serves one compaction (compactionPoolSize).
//   - TextTrees, 1: the fill never asks for a second connection while it holds one (Pool.TextTrees).
//   - Horizon, 1: one connection serves every observation (horizonPoolSize).
//   - Background, Live and Settlements, 1 each: none of their callers asks for a second connection
//     of its pool while it holds one (Pool.Background, Pool.Live, Pool.Settlements).
var minimumPoolSizes = PoolSizes{Shared: 2, Background: 1, Live: 1, Settlements: 1, Rooms: 1, RoomAppends: 1, Leases: 4, Outbox: 1, Compaction: 1, TextTrees: 1, Horizon: 1}

// testHooksListenerConnections is the listener connection a process holds beyond
// listenerConnections under DISPATCH_TEST_HOOKS: the test hooks' fan-out
// (api/test_hooks_fanout.go). No deployment sets the hooks, so ConnectionsPerProcess leaves it out;
// a connection budget is only ever a test process's, which runs with them, so a budget counts it.
const testHooksListenerConnections = 1

// ConnectionsPerTestProcess is the most connections one Dispatch process a test starts opens at
// production's pool sizes: ConnectionsPerProcess and the test hooks' listener
// (testHooksListenerConnections), which a process started with DISPATCH_TEST_HOOKS=1 holds. For a
// process started without the hooks it is one more than it opens, an upper bound. It is the
// smallest connection budget that keeps production's sizes (ScaledPoolSizes).
const ConnectionsPerTestProcess = ConnectionsPerProcess + testHooksListenerConnections

// unscaledConnections is what a process given a connection budget opens outside PoolSizes,
// whatever its budget: the health probe's pool, the registry's, the HNSW freeze's direct
// connection and one connection per listener it may hold at once, the test hooks' included.
const unscaledConnections = healthPoolSize + registryPoolSize + listenerConnections + testHooksListenerConnections + HNSWFreezeConnections

// MinBudget is the fewest connections a test process can be given (WithPoolBudget): every pool at
// its minimum (minimumPoolSizes) and the connections no budget scales (unscaledConnections).
func MinBudget() int { return unscaledConnections + minimumPoolSizes.total() }

// ScaledPoolSizes is the pool sizes of a test process that may open budget connections to Postgres
// in all, the test hooks' listener among them. Every pool starts at its minimum
// (minimumPoolSizes); what the budget leaves beyond the minimums and the connections no budget
// scales (unscaledConnections) is shared among the pools in proportion to what each gives up from
// its production size, rounded down, and the connections the rounding leaves go one each to the
// pools it took most from, so the sizes use the whole budget. A budget that holds production's
// sizes gets exactly them. A budget below MinBudget is refused.
func ScaledPoolSizes(budget int) (PoolSizes, error) {
	least := MinBudget()
	if budget < least {
		return PoolSizes{}, fmt.Errorf("a budget of %d connections is below the %d one Dispatch process opens with every pool at its smallest (store.MinBudget)",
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

// fields is every size in s, in the order PoolSizes declares them.
func (s *PoolSizes) fields() []*int32 {
	return []*int32{&s.Shared, &s.Background, &s.Live, &s.Settlements, &s.Rooms, &s.RoomAppends, &s.Leases, &s.Outbox, &s.Compaction, &s.TextTrees, &s.Horizon}
}

// total is the connections the pools of s may hold together.
func (s PoolSizes) total() int {
	total := 0
	for _, size := range s.fields() {
		total += int(*size)
	}
	return total
}

// Outbox is the pool the events outbox reads and records events through, reads the
// followers and authors a publish routes to, and holds its publisher hold on. Under load the API's
// requests queue for the shared pool's connections, and an outbox statement queued behind them
// holds back every event behind it, or lets the hold lapse; on a pool of its own it waits for none
// of them, and holds no connection a request could use.
func (p *Pool) Outbox() (*Pool, error) {
	opened, err := p.separate(&p.outbox, p.sizes.Outbox, OutboxPool, "events outbox", nil)
	if err != nil {
		return nil, err
	}
	return wrap(opened), nil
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
	return p.separate(&p.compaction, p.sizes.Compaction, CompactionPool, "document compaction", nil)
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
// with 57014 past it. The reads that take a batch's rows and texts by key, the inserts of the
// trees and the retention's deletes are each sized to take seconds (texttreefill's fillBatch,
// fillChunk and retainBatch), so one still running after a minute is one the database is too
// loaded to answer, and the pass that sent it is better ended - its next tick starts again at its
// cursor - than left holding a backend for as long as the load lasts. The count of the rows left
// that a pass makes as it begins grows with the tables instead (texttreefill's rowsLeft): one
// past the minute is logged as a warning and the pass goes on without it. The requests' reads and
// stores of trees run on the shared pool, which this does not bound.
const TextTreeStatementTimeout = time.Minute

// textTreeSessionSettings are the settings each connection of the display tree fill's pool sends
// beside sessionSettings: its statement timeout, as StatementTimeout holds it, in the milliseconds
// Postgres reads a bare number as.
var textTreeSessionSettings = map[string]string{
	"statement_timeout": strconv.FormatInt(StatementTimeout(TextTreeStatementTimeout).Milliseconds(), 10),
}

// TextTrees is where the background display tree fill takes its connections: the reads that take
// a batch's rows and texts by key, the count of the rows left that a pass makes as it begins, the
// inserts of the trees and the retention's deletes, each bounded at TextTreeStatementTimeout. The
// fill is housekeeping that runs for hours - its first pass of a version ends only once every
// stored text has a tree - so on the shared pool it would hold a connection every request reads
// through for that whole time, and on the compaction pool it would queue a document's fold behind
// a batch of markdown readings.
// Unlike the rooms and compaction pools it is inside the nested-acquire guard, because the fill
// reaches it through this type and stores its trees through texttrees.Table, which takes a *Pool:
// the fill drains each batch's cursor before it stores anything, so it never asks for a second
// connection while it holds one.
func (p *Pool) TextTrees() (*Pool, error) {
	opened, err := p.separate(&p.textTrees, p.sizes.TextTrees, TextTreesPool, "display tree fill", textTreeSessionSettings)
	if err != nil {
		return nil, err
	}
	return wrap(opened), nil
}

// horizonPoolSize bounds the pool the event log's safe horizon (events.Horizon) works through. The
// server keeps one Horizon, whose concurrent callers share the one observation in flight, so one
// connection serves every observation. The other statements the Horizon runs share both
// connections with it: the stall diagnosis and the write of the proven horizon (event_horizon),
// which run after an observation has released its waiters, and the reads every GET /auth/whoami and
// the relay's first start make (a mark, the oldest transaction that can write the event log, the
// persisted horizon), each one statement.
const horizonPoolSize = 2

// Horizon is the pool the event log's safe horizon (events.Horizon) takes its observations, its
// marks and the reads beside them, its stall diagnosis and its persist write through. Every reader that pages the event log by a global id cursor - the
// event stream relay, the delivery hub, a references read since a cursor - reads only up to what
// an observation has proven safe. Under load the API's requests queue for the shared pool's
// connections, and an observation queued behind them holds back every live reader of the event
// log; on a pool of its own it waits for none of them, and holds no connection a request could
// use. Like the rooms pool it is outside the nested-acquire guard, because a separate pool cannot
// close the cycle the guard prevents: none of those statements (each one batch or one row) asks
// for a second connection while it holds one.
func (p *Pool) Horizon() (*pgxpool.Pool, error) {
	return p.separate(&p.horizon, p.sizes.Horizon, HorizonPool, "event horizon", nil)
}

// backgroundPoolSize bounds the pool of the background loops and of the work a request leaves
// running after its answer (Pool.Background): the embedding queue, the sweeps, the reconciles, the
// intakes, the architecture ticker, the leased loops' reads and writes. None of them asks for a
// second connection of this pool while it holds one. Six is their share of the sixteen connections
// the request pool gives up (SharedPoolSize).
const backgroundPoolSize = 6

// Background is the pool for background loops and the work a request leaves behind it, so that
// under load a request never queues behind one of their statements for a connection, nor they
// behind a request's. It is wrapped as Outbox is, so the nested-acquire guard holds on it. The
// background pool's own Background is itself.
func (p *Pool) Background() (*Pool, error) {
	if p.name == BackgroundPool {
		return p, nil
	}
	return p.wrapped(&p.background, p.sizes.Background, BackgroundPool, "background", nil)
}

// livePoolSize bounds the pool of the live-update readers: the event relay and the delivery hub.
// Four is their share of the sixteen connections the request pool gives up (SharedPoolSize).
const livePoolSize = 4

// Live is the pool for the live-update readers, so an event reaches the open streams while the
// requests hold every connection of theirs. It is wrapped, as Background is.
func (p *Pool) Live() (*Pool, error) {
	return p.wrapped(&p.live, p.sizes.Live, LivePool, "live", nil)
}

// settlementsPoolSize bounds the pool set aside for document settlements. Four is their share of
// the sixteen connections the request pool gives up (SharedPoolSize).
const settlementsPoolSize = 4

// Settlements is the pool set aside for document settlements, so a burst of settlements - every
// room a shutdown or a timer settles - will neither wait for the requests' connections nor take
// them. It is wrapped, as Background is.
func (p *Pool) Settlements() (*Pool, error) {
	return p.wrapped(&p.settlements, p.sizes.Settlements, SettlementsPool, "settlements", nil)
}

// wrapped is the separate pool held at field (separate), wrapped as a Pool of its own, so the
// nested-acquire guard and the busy errors hold on it as on the request pool.
func (p *Pool) wrapped(field **pgxpool.Pool, size int32, pool, what string, settings map[string]string) (*Pool, error) {
	opened, err := p.separate(field, size, pool, what, settings)
	if err != nil {
		return nil, err
	}
	return wrap(opened), nil
}

// wrap is opened wrapped as a Pool for its callers. The wrapper holds none of the separate pools,
// the lease registry or the close of the pool that opened it, so it opens none (ErrNotRootPool):
// a pool it opened would be one Close and ConnectionsPerProcess never see.
func wrap(opened *pgxpool.Pool) *Pool {
	wrapped := NewPool(opened)
	wrapped.wrapper = true
	return wrapped
}

// SetAcquireBoundForTest bounds each acquire of the pool named name at bound, for a pool this one
// opens after the call: production gives no pool a bound (defaultAcquireBound), and a test that
// shows a full pool's refusal must not wait for as long as its context lets it. A pool already
// open keeps its bound.
func (p *Pool) SetAcquireBoundForTest(name string, bound time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.acquireBounds == nil {
		p.acquireBounds = make(map[string]time.Duration)
	}
	p.acquireBounds[name] = bound
}

// acquireBound is the acquire bound of the pool named name: a test's (SetAcquireBoundForTest),
// else production's (defaultAcquireBound). Its caller holds mu.
func (p *Pool) acquireBoundLocked(name string) time.Duration {
	if bound, ok := p.acquireBounds[name]; ok {
		return bound
	}
	return defaultAcquireBound(name)
}

// separate opens the pool held at field on demand (openSeparateLocked) and closes it with the
// shared pool. It refuses from the moment Close begins (ErrPoolClosed). Each caller holds mu for
// the whole check-and-open so two of them cannot open two pools, and one opened after Close would
// be a pool nobody closes.
func (p *Pool) separate(field **pgxpool.Pool, size int32, pool, what string, settings map[string]string) (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	return p.openSeparateLocked(field, size, pool, what, settings)
}

// healthPool is separate for the health probe's pool, whose close rule is its own: it opens and
// is handed out while Close waits for the other pools' connections, and refuses once Close has
// closed every other pool (healthClosed), so Healthy answers for as long as Close waits.
func (p *Pool) healthPool() (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.healthClosed {
		return nil, ErrPoolClosed
	}
	return p.openSeparateLocked(&p.health, healthPoolSize, HealthPool, "health probe", nil)
}

// openSeparateLocked is the pool held at field, opened when there is none, sized at size and
// copied from the shared pool's configuration. Its connections name themselves after pool in
// pg_stat_activity, after the connection string's own name where it names one, its acquires are
// counted and bounded by an acquire tracer of its own (configurePool, acquireBoundLocked), and they
// send settings in their startup message beside the shared pool's (sessionSettings). The copy
// keeps the shared pool's tracer under the acquire tracer, so its connections give back a large
// statement's arguments on release too (argumentReleaser), and keeps any MaxConnIdleTime and
// HealthCheckPeriod configured on the shared pool (WithMaxConnIdleTime). what names the pool in an
// error. Its caller holds mu and has checked the pool is not closed for it.
func (p *Pool) openSeparateLocked(field **pgxpool.Pool, size int32, pool, what string, settings map[string]string) (*pgxpool.Pool, error) {
	if p.wrapper {
		return nil, ErrNotRootPool
	}
	if *field != nil {
		return *field, nil
	}
	config := p.pool.Config().Copy()
	config.MaxConns = size
	// Both minimums, not just MinConns: a floor inherited from the shared pool's DSN would be
	// a target these pools cannot reach - pool_min_idle_conns=2 on a one-connection health
	// pool - which pgxpool re-attempts, and puddle refuses as full, every health-check period.
	config.MinConns = 0
	config.MinIdleConns = 0
	if len(settings) > 0 {
		if config.ConnConfig.RuntimeParams == nil {
			config.ConnConfig.RuntimeParams = make(map[string]string)
		}
		maps.Copy(config.ConnConfig.RuntimeParams, settings)
	}
	configurePool(config, pool, p.acquireBoundLocked(pool))
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open %s pool: %w", what, err)
	}
	*field = opened
	return opened, nil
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
// Healthy answers while Close waits, because Close closes the health probe's pool last. Use
// keeps counting the closing pools' connections. No other separate pool opens or is handed
// out once Close has begun.
func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	separates := []*pgxpool.Pool{p.rooms, p.roomAppends, p.listen, p.leases, p.outbox, p.compaction, p.textTrees, p.horizon, p.background, p.live, p.settlements}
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
}

// Config returns a copy of the pool's configuration.
func (p *Pool) Config() *pgxpool.Config { return p.pool.Config() }

// Stat reports the pool's current connection counts.
func (p *Pool) Stat() *pgxpool.Stat { return p.pool.Stat() }

// ConnectionUse is how many connections of the shared, document-rooms and room-appends pools are
// in use, and how many those pools have taken back since they opened, whether returned or
// discarded. The health probe's pool is left out: it is how a caller asks whether the database
// answers.
type ConnectionUse struct {
	InUse    int32
	Returned int64
}

// Use reports the shared, document-rooms and room-appends pools' ConnectionUse.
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

// busy maps a call of this pool's that a bound of the server's ended to ErrPoolBusy, or to
// ErrStatementOutcomeUnknown where the call is a statement that commits itself (poolBusy):
// commits is what this call can have left behind at the database.
func (p *Pool) busy(ctx context.Context, err error, commits outcome) error {
	return poolBusy(ctx, p.name, err, commits)
}

// refuseOrPin is the refusal every way this pool hands out a connection makes first, and the
// pinned connection to run the call on where ctx pins one on this pool (nil where it pins none).
// A request refused (poolguard.RefuseRequest) is refused with its refusal. A caller already holding a
// connection of these pools is refused with poolguard.ErrNestedAcquire: its transaction, its open cursor or
// one it acquired (poolguard.HoldsPooledConnection), and its request's pinned connection on every pool but the
// one that pinned it. A pinned read holds its request-pool connection between its statements, so
// a background, live or settlements connection handed to it would be two of these pools'
// connections held by one caller, which is the cycle the guard exists to prevent; the pool that
// pinned it serves it on that very connection instead (pinnedConnection.take). Its callers log the
// refusal themselves (logRefusal), which keys it to the call site that asked for the connection by
// how deep the stack is where it is logged.
func (p *Pool) refuseOrPin(ctx context.Context) (*pinnedConnection, error) {
	if !poolguard.Tracked(ctx) {
		return nil, nil
	}
	if refusal := poolguard.Refused(ctx); refusal != nil {
		return nil, refusal
	}
	if poolguard.HoldsPooledConnection(ctx) || (p.name != RequestsPool && poolguard.ConnectionHeld(ctx)) {
		return nil, poolguard.ErrNestedAcquire
	}
	return p.pinned(ctx), nil
}

// guard is the refusal alone (refuseOrPin), for a method that hands out no connection to run a
// call on.
func (p *Pool) guard(ctx context.Context) error {
	_, err := p.refuseOrPin(ctx)
	if errors.Is(err, poolguard.ErrNestedAcquire) {
		logRefusal()
	}
	return err
}

// connection is what one call runs its statement on: the pgx pool, which takes a connection for
// the call, or the request's pinned connection (PinConnection). pgxpool's Pool and Conn share
// these methods.
type connection interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
	CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error)
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// target is what one call runs on - ctx's pinned connection where it pins one on this pool, else
// the pgx pool - and done, which gives the pinned connection back once the call is over, nil for
// a call on the pgx pool. It refuses a caller already holding a connection (refuseOrPin), and a
// call while another runs on the pinned connection, with poolguard.ErrNestedAcquire. A method that a read at
// a cut cannot use names itself in atCut, and is refused under a cut (RefusedAtCutError) once
// the caller's own refusal has passed and before the pinned connection is taken for it; a method
// that binds its statements to the cut passes "". Every exported method that hands out a
// connection calls it directly, as guard is called, so a refusal records that method's caller.
func (p *Pool) target(ctx context.Context, atCut string) (connection, func(), error) {
	pin, err := p.refuseOrPin(ctx)
	if err != nil {
		if errors.Is(err, poolguard.ErrNestedAcquire) {
			logRefusal()
		}
		return nil, nil, err
	}
	if atCut != "" {
		if err := refuseAtCut(ctx, atCut); err != nil {
			return nil, nil, err
		}
	}
	if pin == nil {
		return p.pool, nil, nil
	}
	conn, done, err := pin.take(ctx, p)
	if err != nil {
		if errors.Is(err, poolguard.ErrNestedAcquire) {
			logRefusal()
		}
		return nil, nil, err
	}
	if conn == nil {
		return p.pool, nil, nil
	}
	return conn, done, nil
}

// finished gives a call's pinned connection back (target); a call on the pgx pool has nothing to.
func finished(done func()) {
	if done != nil {
		done()
	}
}

// joined is release, then done where the call ran on a pinned connection.
func joined(release, done func()) func() {
	if done == nil {
		return release
	}
	return func() {
		release()
		done()
	}
}

// Query runs a query on a pooled connection. The rows hold that connection until they close,
// so the caller counts as holding one for as long as they are open. A cursor is one of this
// pool's three connection-holders - a transaction, an open cursor, and a connection taken
// with Acquire (the durable append's withRoomLock, marked with HoldsConnection) - and work
// done inside the loop - a publish, a follower lookup, a write per row - is exactly the shape
// that wedges the pool. On a pinned connection an open cursor is a call still running on it, so a
// statement inside the loop is refused there too.
//
// Every method below that takes a connection returns ErrPoolBusy for an acquire that ran out the
// pool's bound (acquireTracer), however it reports its errors, and runs on the request's pinned
// connection where its context pins one (PinConnection), under a cut as without one.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	on, done, err := p.target(ctx, "")
	if err != nil {
		return nil, err
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.queryAtCut(ctx, on, done, cut, sql, args)
	}
	rows, err := on.Query(ctx, sql, args...)
	if err != nil {
		finished(done)
		return nil, p.busy(ctx, err, commitsItself)
	}
	// A context without a mark pins nothing, so done is nil for a context the pool cannot see.
	if !poolguard.Tracked(ctx) {
		return rows, nil
	}
	return &trackedRows{Rows: rows, release: joined(poolguard.Hold(ctx), done)}, nil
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

// QueryRow runs a single-row query on a pooled connection. pgxpool defers an acquire's error to
// the row's Scan, so the row maps it there.
func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	on, done, err := p.target(ctx, "")
	if err != nil {
		return errRow{err: err}
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.queryRowAtCut(ctx, on, done, cut, sql, args)
	}
	return busyRow{Row: on.QueryRow(ctx, sql, args...), ends: ctx.Done(), pool: p.name, done: done}
}

// Exec runs a statement on a pooled connection.
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	on, done, err := p.target(ctx, "")
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.execAtCut(ctx, on, done, cut, sql, args)
	}
	tag, err := on.Exec(ctx, sql, args...)
	finished(done)
	return tag, p.busy(ctx, err, commitsItself)
}

// Acquire takes a pooled connection the caller holds until it releases it. Under a pin it hands
// over the request's pinned connection, if it holds one, rather than taking a second; the request's
// next call takes another. Under a cut it is refused (RefusedAtCutError).
func (p *Pool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	conn, err := p.handOver(ctx)
	if conn != nil || err != nil {
		return conn, err
	}
	conn, err = p.pool.Acquire(ctx)
	return conn, p.busy(ctx, err, commitsNothing)
}

// handOver is Acquire's refusal and its pinned connection: poolguard.ErrNestedAcquire for a caller holding a
// connection (refuseOrPin) or a pinned connection a call runs on, RefusedAtCutError under a cut,
// the pinned connection where ctx pins an idle one on this pool, and nil otherwise.
func (p *Pool) handOver(ctx context.Context) (*pgxpool.Conn, error) {
	pin, err := p.refuseOrPin(ctx)
	if err != nil {
		if errors.Is(err, poolguard.ErrNestedAcquire) {
			logRefusal()
		}
		return nil, err
	}
	if err := refuseAtCut(ctx, "Acquire"); err != nil {
		return nil, err
	}
	if pin == nil {
		return nil, nil
	}
	conn, err := pin.handOver(p)
	if err != nil {
		logRefusal()
	}
	return conn, err
}

// AcquireFunc runs fn with a pooled connection - the pinned one under a pin. Only the acquire's
// error is mapped: fn's own is returned as fn returned it. Under a cut it is refused
// (RefusedAtCutError).
func (p *Pool) AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error {
	on, done, err := p.target(ctx, "AcquireFunc")
	if err != nil {
		return err
	}
	if pinned, ok := on.(*pgxpool.Conn); ok {
		defer done()
		return fn(pinned)
	}
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return p.busy(ctx, err, commitsNothing)
	}
	defer conn.Release()
	return fn(conn)
}

// AcquireAllIdle takes every idle connection the pool holds. Under a cut it takes none, as
// Acquire refuses one: its only caller is a test with no cut.
func (p *Pool) AcquireAllIdle(ctx context.Context) []*pgxpool.Conn {
	if err := p.guard(ctx); err != nil {
		return nil
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		return nil
	}
	return p.pool.AcquireAllIdle(ctx)
}

// CopyFrom streams rows into a table on a pooled connection. Under a cut it is refused
// (RefusedAtCutError).
func (p *Pool) CopyFrom(
	ctx context.Context,
	table pgx.Identifier,
	columns []string,
	source pgx.CopyFromSource,
) (int64, error) {
	on, done, err := p.target(ctx, "CopyFrom")
	if err != nil {
		return 0, err
	}
	copied, err := on.CopyFrom(ctx, table, columns, source)
	finished(done)
	return copied, p.busy(ctx, err, commitsItself)
}

// SendBatch runs a batch on a pooled connection. pgxpool defers an acquire's error to the
// results, so the results map it there.
func (p *Pool) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	on, done, err := p.target(ctx, "")
	if err != nil {
		return errBatchResults{err: err}
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.sendBatchAtCut(ctx, on, done, cut, batch)
	}
	return busyBatchResults{BatchResults: on.SendBatch(ctx, batch), ends: ctx.Done(), pool: p.name, done: done}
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

// Begin opens a transaction and marks the request as holding one.
func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) {
	on, done, err := p.target(ctx, "")
	if err != nil {
		return nil, err
	}
	return p.begin(ctx, on, done, pgx.TxOptions{})
}

// BeginTx opens a transaction with options and marks the request as holding one.
func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	on, done, err := p.target(ctx, "")
	if err != nil {
		return nil, err
	}
	return p.begin(ctx, on, done, options)
}

// begin is the body both transaction entry points share, on what target gave them: target runs in
// the exported method, as it does in every exported method that hands out one of this pool's
// connections, so a refusal records the caller that asked for the transaction rather than one of
// this pool's own frames. A transaction on a pinned connection gives it back when it ends. A
// transaction under a context the pool tracks, or with a BeforeCommit step or a pinned connection
// to give back, is a trackedTx, which names its commit's error (commitTimedOut) and clears the
// hold mark, takes the step and gives the connection back where it has them. One with none of
// them is handed on as pgx opened it: its context is no request's - every request's context is
// tracked (poolguard.WithTransactionTracking) - so no answer reads its commit's name
// (admission.WriteUnserved), and a trackedTx around it would only forward its Commit and Rollback.
// A transaction opened under a cut is read-only, whatever access mode options
// name, and binds its statements to that cut (cutTx), around whatever begin would hand on without
// one. A begin query that options name (pgx.TxOptions.BeginQuery) sets its own access mode, so
// under a cut the pool refuses it.
func (p *Pool) begin(ctx context.Context, on connection, done func(), options pgx.TxOptions) (pgx.Tx, error) {
	cut, atCut := asof.CutFrom(ctx)
	if atCut {
		if options.BeginQuery != "" {
			finished(done)
			return nil, &RefusedAtCutError{Method: "BeginTx with BeginQuery", Cut: cut}
		}
		options.AccessMode = pgx.ReadOnly
	}
	tx, err := on.BeginTx(ctx, options)
	if err != nil {
		finished(done)
		return nil, p.busy(ctx, err, commitsNothing)
	}
	beforeCommit, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	if poolguard.Tracked(ctx) || beforeCommit != nil || done != nil {
		tx = &trackedTx{
			Tx:           tx,
			release:      joined(poolguard.Hold(ctx), done),
			beforeCommit: beforeCommit,
			readOnly:     options.AccessMode == pgx.ReadOnly,
		}
	}
	if atCut {
		tx = &cutTx{Tx: tx, cut: cut}
	}
	return tx, nil
}

// BeforeCommit is a step every transaction a request opens takes just before its COMMIT, inside
// that transaction, so what it writes commits with the request's own write or not at all. An
// error from it rolls the transaction back, and Commit returns that error.
//
// Every transaction but a read-only one: the step writes, and Postgres refuses a write inside a
// READ ONLY transaction, which has nothing to mark in any case (Commit).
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

// trackedTx clears the caller's mark however the transaction ends, takes the caller's
// BeforeCommit step before it commits, and names its commit's error for what the commit can have
// left behind (commitTimedOut). It commits and rolls back on its caller's context, as pgx does.
// Callers commit and then run a deferred rollback; the release absorbs that second call. Either
// part may be absent: a context the pool does not track has no mark, and one with no step commits
// as it is.
type trackedTx struct {
	pgx.Tx
	release      func()
	beforeCommit BeforeCommit
	// readOnly is set for a transaction opened read-only (pgx.ReadOnly). Postgres refuses every
	// write inside such a transaction, so it takes no BeforeCommit step (Commit), its COMMIT
	// commits nothing whatever becomes of it, and an answer it never gave leaves nothing in
	// doubt (commitTimedOut).
	readOnly bool
}

func (t *trackedTx) Commit(ctx context.Context) error {
	defer t.end()
	// A read-only transaction takes no step: Postgres refuses every write inside one, and the
	// step is a write (api.markRequestKeyCommitted is a SELECT with an update CTE, which a READ
	// ONLY transaction refuses whether or not the update matches a row). Such a transaction
	// wrote nothing, so it has nothing to mark.
	if t.beforeCommit != nil && !t.readOnly && t.Tx.Conn().PgConn().TxStatus() == 'T' {
		if err := t.beforeCommit(ctx, t.Tx); err != nil {
			// The COMMIT was never sent, so this transaction rolled back and its outcome is
			// known: the error is the step's own.
			_ = t.Tx.Rollback(ctx)
			return err
		}
	}
	return commitTimedOut(ctx, t.readOnly, t.Tx.Commit(ctx))
}

func (t *trackedTx) Rollback(ctx context.Context) error {
	defer t.end()
	return t.Tx.Rollback(ctx)
}

// ErrCommitTimeout is a commit of a transaction that may have written which the database did not
// answer: the socket to Postgres timed out under it while its caller's context was still live,
// which is a bound of this server's that passed on that connection (stalled), or the connection
// ended under it once it was sent (connectionLost: Postgres ending the session, or pgconn closing
// the connection while it read the answer). Its outcome is unknown - the transaction may have
// committed, and nothing the server holds says whether it did - so it is neither a pool that could
// not serve the call (ErrPoolBusy) nor a failure that rolled back: a request answers it 500,
// naming the unknown outcome, and a client must read what it wrote before sending it again
// (admission.WriteUnserved). A commit has no time bound of its own: it runs on its caller's
// context, and a commit that context ended is the caller's own error, not this.
//
// Two unanswered COMMITs are not this and are ErrPoolBusy (commitTimedOut): a read-only
// transaction's, and one of a stall pgconn marks safe to retry, which the COMMIT was never sent
// through. Nothing can have committed in either, so the request is refused and may be sent
// again. The same two COMMITs whose connection ended are not this either, and stay the error
// they are, which ConnectionLost answers as busy: pgconn refuses a COMMIT on a connection it
// closed earlier at its lock (`conn closed`), before anything is sent.
var ErrCommitTimeout = errors.New("the commit was not answered; its outcome is unknown")

// IsCommitTimeout reports whether err is a commit the database did not answer (ErrCommitTimeout).
func IsCommitTimeout(err error) bool { return errors.Is(err, ErrCommitTimeout) }

// commitTimedOut names err for a COMMIT the database did not answer: the socket timed out while
// ctx, the commit's caller's context, was still live, which is a bound of this server's that
// passed on the connection (stalled), or the connection ended under the COMMIT (connectionLost).
// Each is told here rather than left to poolBusy, which never sees a commit, because the outcome
// of a COMMIT whose answer was lost is unknown where every other lost answer leaves the
// transaction rolled back.
//
// Unknown, that is, unless the COMMIT never reached the database or the transaction wrote
// nothing, and both are a busy database like any other the server's bounds ended (ErrPoolBusy) -
// a refusal the caller may make again, answered 503 DATABASE_BUSY rather than with an unknown
// outcome a client would have to read back:
//
//   - a stall pgconn marks safe to retry is one the COMMIT was never sent through, so nothing
//     of the transaction can have committed, exactly as poolBusy reads such a stall for every
//     other call (acquire.go);
//   - a read-only transaction's COMMIT commits nothing whether or not it ran, since Postgres
//     let it write nothing.
//
// A connection that ended under either of those two is returned as it is, for ConnectionLost to
// answer busy in the same way. A commit that failed for any other reason - its caller's context
// ending it among them - and one that did not fail at all, is returned as it is.
func commitTimedOut(ctx context.Context, readOnly bool, err error) error {
	switch {
	case err == nil:
		return nil
	case stalled(ctx, err):
		switch {
		case pgconn.SafeToRetry(err):
			return fmt.Errorf("%w: the database stopped answering before the COMMIT reached it: %w", ErrPoolBusy, err)
		case readOnly:
			return fmt.Errorf("%w: the database did not answer this read-only transaction's COMMIT, which commits nothing: %w", ErrPoolBusy, err)
		}
		return fmt.Errorf("%w: %w", ErrCommitTimeout, err)
	case !readOnly && lostAfterSent(err):
		return fmt.Errorf("%w: the connection ended under the COMMIT: %w", ErrCommitTimeout, err)
	}
	return err
}

// ErrRequestEnded is a commit never started, because the request that would have made it had
// already ended - its client went away, or its own deadline passed - and nothing it wrote is worth
// the locks and the event horizon a commit holds while it runs, for a request that has ended.
// Nothing was committed, which a caller may rely on; the caller's deferred rollback ends the
// transaction. It wraps the context's own error (CommitRefusal), so the API answers a request
// whose client went away as it answers any other failure of such a request
// (admission.WriteUnserved, accesslog.ClosedByClient): its line says 499, and it is still answered
// the error it met, which a client that only half-closed its side reads.
var ErrRequestEnded = errors.New("the request ended before its commit began; nothing was committed")

// CommitRefusal is the error a commit on ctx is refused with when ctx has already ended, or its
// request was refused (RefuseRequest, which it answers as it was given), and nil while it is live.
// A caller reads it where it is about to commit, so a request already gone or refused starts no
// commit, rather than holding its rows, its documents' rooms and the event horizon for a commit
// nobody will read.
func CommitRefusal(ctx context.Context) error {
	if refusal := poolguard.Refused(ctx); refusal != nil {
		return refusal
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrRequestEnded, err)
	}
	return nil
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

// busyRow maps a deferred acquire error to ErrPoolBusy when the row is scanned, and gives back the
// pinned connection the row was read on, if any, once it is. The call it carries the error of is
// the statement itself, which runs outside any transaction (commitsItself).
type busyRow struct {
	pgx.Row
	ends <-chan struct{}
	pool string
	done func()
}

func (r busyRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	finished(r.done)
	return poolBusyUntil(r.ends, r.pool, err, commitsItself)
}

// busyBatchResults maps a deferred acquire error to ErrPoolBusy in every result the caller reads,
// and gives back the pinned connection the batch ran on, if any, once it closes. Its statements
// run outside any transaction, as a single statement's do (commitsItself).
type busyBatchResults struct {
	pgx.BatchResults
	ends <-chan struct{}
	pool string
	done func()
}

func (b busyBatchResults) Exec() (pgconn.CommandTag, error) {
	tag, err := b.BatchResults.Exec()
	return tag, poolBusyUntil(b.ends, b.pool, err, commitsItself)
}

func (b busyBatchResults) Query() (pgx.Rows, error) {
	rows, err := b.BatchResults.Query()
	return rows, poolBusyUntil(b.ends, b.pool, err, commitsItself)
}

func (b busyBatchResults) QueryRow() pgx.Row {
	return busyRow{Row: b.BatchResults.QueryRow(), ends: b.ends, pool: b.pool}
}

func (b busyBatchResults) Close() error {
	err := b.BatchResults.Close()
	finished(b.done)
	return poolBusyUntil(b.ends, b.pool, err, commitsItself)
}
