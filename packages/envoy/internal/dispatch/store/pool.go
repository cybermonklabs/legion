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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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

// Pool is a Dispatch connection pool: the system pool Open opens, a request pool OpenRequestPool
// opens beside it, or a pool NewPool wraps. Every way it hands out a connection refuses one
// asked for while the caller already holds one; see poolguard.ErrNestedAcquire. The pgx pool is private
// so no caller can reach past the refusal.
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
//
// The system pool runs as the login that owns the tables and meets no policy. A request pool runs
// each statement as RequestRole under the viewer ctx carries (WithViewer), hands a statement of
// the server's own work (WithSystemWork) to the system pool, and refuses one under neither
// (ErrNoViewer). The nested-acquire mark is one mark across both pools.
type Pool struct {
	pool    *pgxpool.Pool
	request *requestPart
	// mu guards the separate pools (rooms, roomAppends, health, listen, leases, outbox,
	// compaction, textTrees, horizon) and leaseCallers, so that each one's creation and this
	// pool's close take one lock and a caller that loses the race is told the pool is closed
	// rather than opening one nothing will ever close. It also guards leaseExit, closed,
	// healthClosed and healthRetirements, and each healthRetirementsDone.Add, which
	// releaseOrRetireHealthConn makes in the same hold of mu that counts the retirement.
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
	requests                []*Pool
	// sizes is what Sizes answers.
	sizes PoolSizes
	// closed refuses every separate pool but the health probe's from the moment Close begins
	// (separate); healthClosed refuses that one too, once Close has closed every other pool
	// (healthPool).
	closed       bool
	healthClosed bool
}

// NewPool wraps an open pgx pool as a system pool, whose separate pools open at production's sizes.
func NewPool(pool *pgxpool.Pool) *Pool {
	return &Pool{pool: pool, sizes: productionPoolSizes}
}

// textTreeVersions is p's set of ensured display-tree versions, which it makes on first use.
func (p *Pool) textTreeVersions() *ensuredVersions {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ensuredTextTreeVersions == nil {
		p.ensuredTextTreeVersions = &ensuredVersions{versions: map[int]struct{}{}}
	}
	return p.ensuredTextTreeVersions
}

// Sizes is how many connections each pool PoolSizes names may hold: production's, unless a test
// process's connection budget scaled them (WithPoolBudget). On a Pool NewPool wraps, Outbox's and
// TextTrees' among them, it is productionPoolSizes whatever the wrapped pool holds, so it states no
// wrapper's own limit.
func (p *Pool) Sizes() PoolSizes { return p.sizes }

// requestPoolSize and systemPoolSize bound the request and system pools in code. pgx's default,
// max(4, NumCPU), is four on production's one Fargate task at cpu="512", and a connection per
// blocked writer is all it takes to starve everything else: with four writers parked on one
// issue's row lock, a read of an unrelated issue waited the whole seventeen seconds the lock
// was held, where sixteen connections served 3,853 such reads at a four-millisecond median.
// The ceilings are picked here rather than derived from the task's CPU allotment or read out of
// the DSN another repository's URL builder writes. Sixteen were too few: a request takes
// a connection per statement one after another
// (an issue read once took six statements, two more when the issue had documents, two more when
// it had open asks, and one per artifact; it now takes two batches),
// so under ~240 agent requests a minute the API held all sixteen and every other request waited
// seconds for one. The relay pool, the GitHub GraphQL lanes and the health retirement
// allowance take their connections from the same budget of 64 without growing it.
// The database bounds it from above. Dispatch's
// database is the gcp:Dispatch
// component's Cloud SQL Postgres instance, whose default max_connections follows its tier's
// memory (https://cloud.google.com/sql/docs/postgres/flags, max_connections), and every server
// pod opens up to ConnectionsPerProcess. During a roll, every pod that holds connections (the
// replicas, the surge pod and pods still terminating, for up to their grace period) times that
// sum must fit in max_connections less PostgreSQL's 3 superuser-reserved slots, so raising a pool
// or the pod count is checked against it: read SHOW max_connections on the instance before
// raising either. A new pool, or a new permanent Listener caller, goes into
// ConnectionsPerProcess with it.
//
// The request pool takes 38 of the 51 connections left of that budget, since every request's own
// statements run on it. The system pool keeps 13 for what runs as the tables' owner: the
// background loops, the document service, and the read that resolves each request's caller.
const (
	requestPoolSize = budgetedPoolSize - systemPoolSize
	systemPoolSize  = 13

	budgetedPoolSize = 64 - healthRetirementAllowance - relayPoolSize - 2*githubGraphQLLanePoolSize
)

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

// roomAppendsPoolSize bounds the connections the document rooms' browser updates are stored on
// (Pool.RoomAppends). The docs package's appendRoomTx takes one for each transaction it runs, a
// room's batch of browser updates and the append of its parked bytes among them, and a room's load
// can open one ahead of its first batch (warmRoomAppends). A room's queued browser updates are
// stored together, in one transaction, so a room holds a connection for its batch's few round
// trips, and a handful of connections serve many rooms writing at once. Eight is twice the rooms
// pool and an eighth of the request and system pools together: every connection here is one more
// in the server's total against the database's limit, so it is small on purpose, and a room that
// finds all eight held waits until one is given back.
//
// It cannot deadlock. A batch holds its connection and the document's advisory lock and takes no
// other connection (poolguard.HoldsConnection stays on its context, so a read of the system or
// request pool under it is refused), and no holder of a document lock ever waits for a connection
// of this pool: settlements, live writes and the other withRoomLock callers take theirs where they
// always have, so every holder of a lock a batch can wait on finishes without one of these
// connections.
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
// second connection from the system or request pool is exactly what deadlocks it (poolguard.ErrNestedAcquire), so
// the loads have their own, opened on demand and closed with this pool: one per store, not one
// per caller who wants to read a document.
func (p *Pool) Rooms() (*pgxpool.Pool, error) {
	return p.separate(&p.rooms, p.sizes.Rooms, "document rooms", roomsApplicationName, nil)
}

// RoomAppends is where a document room stores its browser updates: a batch of one room's queued
// updates takes a connection here, holds it and the document's advisory lock for one transaction,
// and gives it back (roomAppendsPoolSize says why that cannot deadlock). On a pool of their own
// the appends wait for no request and hold no connection a request could use, and a request
// waits for none of them.
func (p *Pool) RoomAppends() (*pgxpool.Pool, error) {
	return p.separate(&p.roomAppends, p.sizes.RoomAppends, "document room appends", roomAppendsApplicationName, nil)
}

// Healthy reports the highest schema migration Postgres has applied, read within
// healthProbeTimeout on a connection of a pool nothing else uses; the read is the reachability
// probe too, so an error means the database did not answer. /healthz makes this read through
// HealthyOnBy on clock.Real, under the end its handler is given (the zero value, healthProbeTimeout,
// in a deployment), and it must never queue behind a writer: proving the system pool has a free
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
// system pool's configuration and hijacked, so it holds no system connection. The caller closes it.
// The events outbox (outbox/lease.go) holds one for the life of the process, as does the test
// hooks' fan-out (api/test_hooks_fanout.go) under DISPATCH_TEST_HOOKS; the delivery hub
// (api/delivery_live_hub.go) and the event stream relay (api/event_stream_relay.go) each hold one
// while something subscribes to them, and close it when the last subscriber leaves. A connection
// of the system pool held that long would be one fewer for every caller of it, and a LISTEN on a
// pooled connection would end when the pool recycled it.
func (p *Pool) Listener(ctx context.Context) (*pgx.Conn, error) {
	if err := refuseAtCut(ctx, "Listener"); err != nil {
		return nil, err
	}
	listen, err := p.separate(&p.listen, listenerPoolSize, "listener", "", nil)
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
// system- or request-pool caller cannot close the cycle the guard prevents, so a request holding
// one of their transactions may use one. Two such connections are held per process: the shared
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
// (duty.Hold: the two delivery intakes', the Legion state intake's and the CI intake's) and the
// keyword fill's hold are taken on, and the keyword fill's batches run on. The requirement is one
// connection per caller that can be using one at the same moment, and it is a caller and not a
// lease or a hold that needs one.
//
// Exclusive takes its connection before it learns whether the lease is held, so a pass that skips
// because the other process holds the lease holds a connection for that round trip too.
// Thirty names are leased. The fourteen timer loops also record each pass in duty_passes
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
//   - key-fill: the fill of the rows' keys (api.RunKeyFill), on the caller of the embeddings
//     project_key fill, once that fill is done.
//   - meaning-vectors-fill: the meaning vector fill (api.RunMeaningVectorsFill).
//   - search-items-fill: the search items fill (api.RunSearchItemsFill).
//   - parent-status-repair-once-ready, retire-plain-refresh-tokens, restore-decided-wordings and
//     fill-review-content-hashes: the four sequential boot repairs (bootRepairJobs in
//     cmd/dispatch), which share one caller.
//   - merge-window-reconcile: the merge window reconcile (delivery.WindowReconcile).
//   - merge-window-github-readiness-repair: event-driven reads that can run while a census holds its lease.
//   - merge-window-github-readiness-sweep: the independent completeness census and check reads.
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
// system pool, which a connection of the system pool held that long could not do
// (ErrNestedAcquire). Its passes run one at a time on its one goroutine, the pass after each LISTEN
// of the process's hub that settles a mark whose notification no process received among them, so
// one connection serves it.
//
// Each of the three take-over intakes holds its durable's hold, every statement of which runs alone
// on a connection of this pool. Two can be in flight per intake at once: the hold's renewal
// goroutine (duty.Hold's renew, every 5 s, each bounded by the renew interval), and the intake's own
// goroutine (duty.HoldToken, duty.TryHold, SetToken, Release, one at a time), whose SetToken runs
// inside the take-over beside its lease's connection. That is six more callers. The CI copy,
// receipt, and repair holds each have two callers: renewal and the intake goroutine, with no
// take-over (delivery.ReserveCIIntakeLeases).
//
// The keyword fill (textversions.Run) holds a hold of its own, search-text-versions-fill, for as
// long as its process fills the keyword table. Its own goroutine takes and releases the hold and
// runs the fill's batches and reads on this pool, one statement or one batch's transaction at a
// time, and the hold's renewal goroutine renews it beside them, so a renewal never waits behind a
// batch: that is two more callers (textversions.ReserveLeases).
//
// LeasePoolSize is exactly those callers: the headroom is zero. A renewal that waited
// for a connection behind a compaction pass, which holds its lease for minutes, would see its hold
// reported lost at the loss deadline and the durable's delivery stop, so the next caller added
// here - a leased loop, or another hold - takes a connection of its own in this count. They
// cannot come from the request or system pool: a lease is held for the whole pass, which is
// minutes for the compaction, and those pools' connections are what every request reads
// through. The document compaction holds only its lease here: each document it compacts reads and
// writes on the compaction pool (Pool.Compaction).
//
// The Legion state intake (legion.Intake) is three of those callers - its durable's consumer
// lease, its hold's statements and its hold's renewal (legion.ReserveLeases) - the keyword fill's
// hold two more, the CI verify loop one more, the reference forms drain one more, the per-issue
// Legion facts one more, the merge window reconcile one more, the merge window's evaluator one
// more, the search items fill one more, the meaning vector fill one more, the check states settler
// one more, the HNSW freeze one more, the four sequential boot repairs one more, the three CI
// intake holds and renewals six more, and the push sender's hold and renewal two more.
// The parent status repair before a process serves uses issue owner locks instead of a lease.
// The HNSW freeze also opens one direct work connection (HNSWFreezeConnections).
// The merge window readiness repair and sweep reserve two more leases.
// A serving process opens at most 138 connections (ConnectionsPerProcess, including
// healthRetirementAllowance). Count serving, surge and terminating pods and other clients
// together, and read SHOW max_connections before changing replica or roll limits.
//
// Nothing counts the callers by hand. Each of them reserves one of these connections by name
// before the server starts any of its loops, whether or not this configuration runs that loop
// (LeaseCallers.For, cmd/dispatch/startup_leases.go), and the server refuses to serve unless the
// reservations are exactly LeasePoolSize (LeaseCallers.Complete). So a leased loop or a hold
// added without a connection here, and a connection added here without a caller, stops the
// process at its start rather than leaving a renewal to wait behind a pass that runs for
// minutes.
//
// The check sees only callers that reserve a name. For hands every name the same pool, so a
// goroutine added inside a caller that has reserved already, and one reservation passed to a
// second consumer, take a connection nothing counted, and the count still matches: each caller
// that can hold a connection while another does needs a reservation of its own.
const LeasePoolSize = 46

// Leases is the registry of the lease pool's callers. A periodic maintenance loop takes the
// connection it holds its lease on here, so that only one process runs each pass
// (duty.Exclusive): the lease is a session-level advisory lock, so it lives on one connection for
// the length of the pass and dies with it; a connection of the system pool held that long would
// be one fewer for every request, and a pass that then read through the system pool - which is
// what a pass does - would be a caller holding two of its connections (poolguard.ErrNestedAcquire). The
// intakes - the delivery intakes and the Legion state intake - and the keyword fill take and renew
// their holds here too (duty.Hold), so a renewal never waits behind a request for a system
// connection, and the keyword fill writes its batches here beside its hold.
//
// The pool itself is not handed out: a caller reaches a connection only through the reservation
// it takes by name (For), which is what ties LeasePoolSize to the callers the process really
// wires. Every call returns the one registry this pool keeps, so every caller counts in the same
// place.
func (p *Pool) Leases() (*LeaseCallers, error) {
	if err := p.refuseOnRequest("the loop leases pool"); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if p.leaseCallers == nil {
		leases, err := p.openSeparateLocked(&p.leases, p.sizes.Leases, "loop leases", "", nil)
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
// opened. It holds the callers to LeasePoolSize, production's size, in a test process whose
// connection budget opened the pool smaller (ScaledPoolSizes) too: what it checks is the wiring a
// deployment runs, and that process's callers take turns at the connections its budget left them.
func (c *LeaseCallers) Complete() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reserved) == LeasePoolSize {
		return nil
	}
	return fmt.Errorf("%d callers reserved a connection of the lease pool and it has %d: it holds one connection per caller that can be inside a lease or a hold statement at the same moment, so a caller added here is a connection added in store.LeasePoolSize; reserved: %s",
		len(c.reserved), LeasePoolSize, strings.Join(c.reserved, ", "))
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
// The pool is separate from the system pool but counts toward ConnectionsPerProcess.
const registryPoolSize = 1

// RegistryPoolSize returns the maximum number of connections in the server process registry's pool.
func RegistryPoolSize() int32 { return registryPoolSize }

// ListenerConnections is how many connections the listener pool dials and hands off at once in
// production: the events outbox's LISTEN on dispatch_events, dispatch_delivery_intents and
// dispatch_duty_holds (outbox/lease.go) and the document rooms' two (Dedicated) - the shared
// listener hub that room sync and cmd/dispatch's woken background loops are registered on, and the
// NOTIFY sender, which opens at the first send and then stays open - each held for the life of the
// process, and the delivery hub's and the event stream relay's, each held only while something
// subscribes to them. A process nobody streams from and no live view is open on holds three of
// the five; the count is what it may hold at once, which is why it is no longer named for
// permanence. The outbox's LISTEN is its own rather than a registration on the hub, as the delivery
// hub's and the event stream relay's are: the LISTEN starts and stops inside outbox.Outbox.Run,
// while the hub takes no registration once it runs. cmd/dispatch builds and runs the outbox with or
// without NATS (with none it only relays delivery intents). The test hooks' fan-out
// (api/test_hooks_fanout.go) holds a sixth under DISPATCH_TEST_HOOKS alone, which production never
// sets, so it is not counted here.
const ListenerConnections = 5

// HNSWFreezeConnections counts the one direct per-pass connection on which hnswfreeze
// reads the catalog and vacuums heaps. It is separate from both the lease and request pools,
// and remains one connection at every test budget.
const HNSWFreezeConnections = 1

// HealthRetirementConnections is the health retirement allowance (healthRetirementAllowance) as
// ConnectionsPerProcess counts it: backends of failed health connections still closing beside the
// health pool's own, which no pool's size holds, so no pool's gauge carries them.
const HealthRetirementConnections = healthRetirementAllowance

// ConnectionsPerProcess is the most Postgres backends one Dispatch server process opens at
// production's pool sizes, which every deployment runs: every pool's size - the request,
// system, rooms,
// room-appends, health, lease, outbox, delivery relay, compaction, display-tree-fill and GitHub
// GraphQL pools, the registry's own pool (processes.Register) and the event horizon's (Horizon) -
// the one-backend health retirement allowance (healthRetirementAllowance) for a retiring health
// backend overlapping a replacement, the listener connections it may hold at once
// (ListenerConnections), which the listener pool dials and hands off rather than holds, and the
// HNSW freeze's direct connection (HNSWFreezeConnections). Transient PostgreSQL cancel sockets are
// not server backends and are outside this count. A test process given DISPATCH_TEST_POOL_BUDGET
// opens at most that budget instead (ScaledPoolSizes). The server's start check multiplies the
// production ceiling by DISPATCH_CONNECTION_PROCESSES and refuses to start when the product passes
// DISPATCH_CONNECTION_BUDGET (cmd/dispatch, collectConnectionBudget). One connection is not in
// it: while a migration runs, the migration runner's lock watch (pgmigrate's Locking.watchExec)
// dials a connection of its own beside the migration's, to read what the migration's backend
// waits for, and closes it when the migration's statement returns. So the infra component's
// connection budget counts the lock watch as a process kind of its own, of one connection, beside
// the server's processes.
const ConnectionsPerProcess = requestPoolSize + systemPoolSize + RoomsPoolSize + roomAppendsPoolSize + healthPoolSize + healthRetirementAllowance + LeasePoolSize + outboxPoolSize + relayPoolSize + compactionPoolSize + textTreePoolSize + registryPoolSize + horizonPoolSize + ListenerConnections + HNSWFreezeConnections + 2*githubGraphQLLanePoolSize

// PoolSizes is how many connections each of a process's own pools may hold: the request pool, the system
// pool and the separate pools Pool opens on demand. Only a test process given a connection budget
// runs smaller sizes than productionPoolSizes (WithPoolBudget, ScaledPoolSizes), so that the
// Dispatch processes a test suite starts fit a test server too small for production's. The health
// probe's pool and retirement allowance, the registry's pool, the HNSW freeze's direct connection
// and the listener connections are the same whatever the budget (unscaledConnections), so none of
// them is here.
type PoolSizes struct {
	Request               int32
	System                int32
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

// productionPoolSizes is every pool at its constant: what Open and NewPool give, and so what every
// deployment runs.
var productionPoolSizes = PoolSizes{
	Request: requestPoolSize, System: systemPoolSize, Rooms: RoomsPoolSize, RoomAppends: roomAppendsPoolSize, Leases: LeasePoolSize,
	Outbox: outboxPoolSize, Relay: relayPoolSize, Compaction: compactionPoolSize, TextTrees: textTreePoolSize,
	Horizon:           horizonPoolSize,
	GitHubGraphQLBulk: githubGraphQLLanePoolSize, GitHubGraphQLTargeted: githubGraphQLLanePoolSize,
}

// minimumPoolSizes is the smallest size at which each pool still serves every caller without a
// deadlock, the floor ScaledPoolSizes keeps it at:
//
//   - Request, 2: the reads a request makes side by side (poolguard.ReadSideBySide) each take one
//     connection and hold no other, so they take turns; two let a hedged search start its second
//     read beside its first.
//   - System, 2: a caller that holds a connection asks for no second one on the same context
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
//     uses the separate system pool to check or record a GitHub cooldown.
var minimumPoolSizes = PoolSizes{Request: 2, System: 2, Rooms: 1, RoomAppends: 1, Leases: 4, Outbox: 1, Relay: 1, Compaction: 1, TextTrees: 1, Horizon: 1, GitHubGraphQLBulk: 1, GitHubGraphQLTargeted: 1}

// testHooksListenerConnections is the listener connection a process holds beyond
// ListenerConnections under DISPATCH_TEST_HOOKS: the test hooks' fan-out
// (api/test_hooks_fanout.go). No deployment sets the hooks, so ConnectionsPerProcess leaves it out;
// DISPATCH_TEST_POOL_BUDGET applies only to a test process, which runs with the hooks, so its
// budget counts this connection.
const testHooksListenerConnections = 1

// ConnectionsPerTestProcess is the most connections one Dispatch process a test starts opens at
// production's pool sizes: ConnectionsPerProcess and the test hooks' listener
// (testHooksListenerConnections), which a process started with DISPATCH_TEST_HOOKS=1 holds. For a
// process started without the hooks it is one more than it opens, an upper bound. It is the
// smallest connection budget that keeps production's sizes (ScaledPoolSizes).
const ConnectionsPerTestProcess = ConnectionsPerProcess + testHooksListenerConnections

// unscaledConnections is what a process given a connection budget reserves outside PoolSizes,
// whatever its budget: the health probe's pool and retirement allowance, the registry's pool, the
// HNSW freeze's direct connection and one connection per listener it may hold at once, the test
// hooks' included.
const unscaledConnections = healthPoolSize + healthRetirementAllowance + registryPoolSize + ListenerConnections + testHooksListenerConnections + HNSWFreezeConnections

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
	return []*int32{&s.Request, &s.System, &s.Rooms, &s.RoomAppends, &s.Leases, &s.Outbox, &s.Relay, &s.Compaction, &s.TextTrees, &s.Horizon, &s.GitHubGraphQLBulk, &s.GitHubGraphQLTargeted}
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
// requests queue for the request and system pools, and an outbox statement queued behind them
// holds back every event behind it, or lets the hold lapse; on a pool of its own it waits for none
// of them, and holds no connection a request could use.
func (p *Pool) Outbox() (*Pool, error) {
	opened, err := p.separate(&p.outbox, p.sizes.Outbox, "events outbox", "", nil)
	if err != nil {
		return nil, err
	}
	return NewPool(opened), nil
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
// request pool's connections, and every statement of a relay queued behind them holds back the
// post it is sending: a burst of 40 direct messages to one session grew that pool from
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
// opened at once (the minConns of openPoolLocked), and is a no-op once it is open. The boot opens
// it before it builds the outbox (cmd/dispatch), rather than leaving it to the first relay,
// because a pool that builds a connection on demand makes the first relay of a burst wait for that
// build - the 50 ms of a dial here, and far longer where the burst is itself what the dials queue
// behind. A failure to open it fails the boot, as the outbox pool's does.
//
// It refuses from the moment Close begins, as separate does: a pool opened after Close would be
// one nobody closes.
func (p *Pool) OpenRelay() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	if p.relay.Load() != nil {
		return nil
	}
	opened, err := p.openPoolLocked(p.sizes.Relay, p.sizes.Relay, "delivery relay", relayApplicationName, nil)
	if err != nil {
		return err
	}
	p.relay.Store(opened)
	return nil
}

type relayPoolKey struct{}

// OnRelayPool marks ctx so that every statement this pool sends under it runs on the delivery
// relay's pool (relayPoolSize) rather than on the system pool: a read, a connection it hands out
// (Acquire, AcquireFunc), a copy, a batch, and a transaction that Begin or BeginTx opens with
// every statement of that transaction. The relay marks its own context (api.relayIntent) and so
// do the intent pass and the renewal of the claims it holds (internal/dispatch/outbox), so a
// statement of a relay runs there wherever it is written.
//
// The mark changes which pool a statement takes its connection from and nothing else: the
// nested-acquire guard and the hold marks are the same under it, since a relay still holds one
// connection at a time (poolguard.ErrNestedAcquire).
//
// A pool with no relay pool open ignores the mark and sends the statement on its own connections, as
// a Pool that NewPool wrapped around another pool does - the Outbox and TextTrees views, which
// nothing opens a relay pool on - and as this pool does before the boot opens one. So does a
// statement of Query, QueryRow, Exec or a batch under a cut (asof.WithCut), each of which runs in
// a read-only transaction the pool opens on its own connections (pool_cut.go). A transaction that
// Begin or BeginTx opens follows the mark under a cut as at the present (begin takes pgxFor
// either way), so a marked one opened under a cut is read-only on the relay's pool; the relay
// reads at no cut. AcquireAllIdle takes the pool's own idle connections whatever the mark: its
// one caller is a test of that pool.
func OnRelayPool(ctx context.Context) context.Context {
	return context.WithValue(ctx, relayPoolKey{}, true)
}

// pgxFor is the pgx pool a statement sent under ctx runs on: the delivery relay's where ctx
// carries the relay mark and this pool has one open, and p's own otherwise.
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
// lock on while it writes the fold back. Compaction is housekeeping. On the system pool its write
// would hold a connection every request reads through while it waits for the document's lock, and
// on the rooms pool its read would queue a room's load behind a log it is folding; on a pool of
// its own it takes neither. Like the rooms pool it is outside the nested-acquire guard, because a
// separate pool cannot close the cycle the guard prevents.
func (p *Pool) Compaction() (*pgxpool.Pool, error) {
	return p.separate(&p.compaction, p.sizes.Compaction, "document compaction", compactionApplicationName, nil)
}

// compactionApplicationName is how a connection of the compaction pool (Pool.Compaction) names
// itself in pg_stat_activity, as the room pools' do, so a reader of the database's sessions - the
// load harness's count of the request and system pools' share among them - tells a compaction
// from a request.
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
// The requests' reads and stores of trees run on the request pool, which this does not bound.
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
// fill is housekeeping that runs for hours - its first pass of a version ends only once every
// stored text has a tree - so on the system pool it would hold a connection every request reads
// through for that whole time, and on the compaction pool it would queue a document's fold behind
// a batch of markdown readings.
// Unlike the rooms and compaction pools it is inside the nested-acquire guard, because the fill
// reaches it through this type and stores its trees through texttrees.Table, which takes a *Pool:
// the fill drains each batch's cursor before it stores anything, so it never asks for a second
// connection while it holds one.
func (p *Pool) TextTrees() (*Pool, error) {
	opened, err := p.separate(&p.textTrees, p.sizes.TextTrees, "display tree fill", "", textTreeSessionSettings)
	if err != nil {
		return nil, err
	}
	// The pool this wraps is the same database's, so it shares the set of versions known to have
	// a partition of text_trees.
	wrapped := NewPool(opened)
	wrapped.ensuredTextTreeVersions = p.textTreeVersions()
	return wrapped, nil
}

// horizonPoolSize bounds the pool the event log's safe horizon (events.Horizon) works through. The
// server keeps one Horizon, whose concurrent callers share the one observation in flight, so one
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
// marks and the reads beside them, its stall diagnosis and its persist write through. Every reader that pages the event log by a global id cursor - the
// event stream relay, the delivery hub, a references read since a cursor - reads only up to what
// an observation has proven safe. Under load the API's requests queue for the request and system
// pools' connections, and an observation queued behind them holds back every live reader of the event
// log; on a pool of its own it waits for none of them, and holds no connection a request could
// use. Like the rooms pool it is outside the nested-acquire guard, because a separate pool cannot
// close the cycle the guard prevents: none of those statements (each one batch or one row) asks
// for a second connection while it holds one.
func (p *Pool) Horizon() (*pgxpool.Pool, error) {
	return p.separate(&p.horizon, p.sizes.Horizon, "event horizon", "", nil)
}

// githubGraphQLPool supplies sessions for one lane. Cooldown queries use the system pool.
func (p *Pool) githubGraphQLPool(bulk bool) (*pgxpool.Pool, error) {
	if bulk {
		return p.separate(&p.githubGraphQLBulk, p.sizes.GitHubGraphQLBulk, "GitHub bulk GraphQL", "dispatch-github-graphql-bulk", nil)
	}
	return p.separate(&p.githubGraphQLTargeted, p.sizes.GitHubGraphQLTargeted, "GitHub targeted GraphQL", "dispatch-github-graphql-targeted", nil)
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
	if err := ExecLockWait(ctx, conn, `select pg_advisory_lock(`+graphQLSlotSQLKey+`)`, installation, bulk); err != nil {
		// Cancellation can race the server granting the lock. Do not reuse that session.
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
// system pool. It refuses from the moment Close begins (ErrPoolClosed). Each caller holds mu for
// the whole check-and-open so two of them cannot open two pools, and one opened after Close would
// be a pool nobody closes.
func (p *Pool) separate(field **pgxpool.Pool, size int32, name, applicationName string, settings map[string]string) (*pgxpool.Pool, error) {
	if err := p.refuseOnRequest("the " + name + " pool"); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	return p.openSeparateLocked(field, size, name, applicationName, settings)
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
	return p.openSeparateLocked(&p.health, healthPoolSize, "health probe", healthApplicationName, nil, func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	})
}

// openSeparateLocked is the pool held at field, opened when there is none (openPoolLocked),
// sized at size and building each of its connections on demand. Its caller holds mu and has
// checked the pool is not closed for it.
func (p *Pool) openSeparateLocked(field **pgxpool.Pool, size int32, name, applicationName string, settings map[string]string, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	if *field != nil {
		return *field, nil
	}
	opened, err := p.openPoolLocked(size, 0, name, applicationName, settings, configure...)
	if err != nil {
		return nil, err
	}
	*field = opened
	return opened, nil
}

// openPoolLocked opens a pool of size connections, minConns of them opened at once, copied from
// the system pool's configuration. Its connections name themselves applicationName in
// pg_stat_activity, or keep the system pool's name when it is empty, and send settings in their
// startup message beside the system pool's (sessionSettings). The copy keeps the system pool's
// tracer, so its connections give back a large statement's arguments on release too
// (argumentReleaser), and keeps any MaxConnIdleTime and HealthCheckPeriod configured on the shared
// pool (WithMaxConnIdleTime). Each configure function then adjusts the copy before the pool opens.
// Its caller holds mu and has checked the pool is not closed for it.
//
// Both minimums are written here rather than inherited: a floor the system pool's DSN set would
// be a target most of these pools cannot reach - pool_min_idle_conns=2 on a one-connection health
// pool - which pgxpool re-attempts, and puddle refuses as full, every health-check period. So a
// pool that builds its connections on demand passes 0 for minConns, and one that wants them all
// at once passes its own size (OpenRelay), which it can always reach; MinIdleConns stays 0 either
// way, since MinConns is already the whole pool's floor.
func (p *Pool) openPoolLocked(size, minConns int32, name, applicationName string, settings map[string]string, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	config := p.pool.Config().Copy()
	config.MaxConns = size
	config.MinConns = minConns
	config.MinIdleConns = 0
	if applicationName != "" || len(settings) > 0 {
		if config.ConnConfig.RuntimeParams == nil {
			config.ConnConfig.RuntimeParams = make(map[string]string)
		}
		maps.Copy(config.ConnConfig.RuntimeParams, settings)
		if applicationName != "" {
			config.ConnConfig.RuntimeParams["application_name"] = applicationName
		}
	}
	for _, fn := range configure {
		fn(config)
	}
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open %s pool: %w", name, err)
	}
	return opened, nil
}

// ArmLeaseExit gives serving shutdown's deadline to Close. It bounds only Close's wait for
// cancelled callbacks still running under duty.Exclusive, not its wait for database statements.
func (p *Pool) ArmLeaseExit(deadline time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leaseExit = deadline
}

// Close closes the pool, its separate pools and its request pools. It waits for acquired connections to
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
	p.closed = true
	separates := []*pgxpool.Pool{p.rooms, p.roomAppends, p.listen, p.leases, p.outbox, p.relay.Load(), p.compaction, p.textTrees, p.horizon, p.githubGraphQLBulk, p.githubGraphQLTargeted}
	for _, request := range p.requests {
		separates = append(separates, request.pool)
	}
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

// Config returns a copy of the pool's configuration.
func (p *Pool) Config() *pgxpool.Config { return p.pool.Config() }

// Stat reports the pool's current connection counts.
func (p *Pool) Stat() *pgxpool.Stat { return p.pool.Stat() }

// PoolStats is one open pool's connection counts.
type PoolStats struct {
	Name string
	Stat *pgxpool.Stat
}

// Stats reports the connection counts of this pool, "system", of the request pools beside it,
// "requests", and of every opened separate pool, in one fixed order. An unopened separate pool is omitted and never opened by reading Stats, so scraping it
// opens no connection.
func (p *Pool) Stats() []PoolStats {
	p.mu.Lock()
	type entry struct {
		name string
		pool *pgxpool.Pool
	}
	entries := make([]entry, 0, 16)
	for _, request := range p.requests {
		entries = append(entries, entry{"requests", request.pool})
	}
	entries = append(entries, []entry{
		{"system", p.pool},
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
	}...)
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

// ConnectionUse is how many connections of the pools Pool.Use reads are in use, and how many those
// pools have taken back since they opened, whether returned or discarded. The health probe's pool is left out: it is how a caller asks whether the database
// answers.
type ConnectionUse struct {
	InUse    int32
	Returned int64
}

// Use reports ConnectionUse for p, its document-rooms and room-appends pools and its request pools.
func (p *Pool) Use() ConnectionUse {
	p.mu.Lock()
	pools := []*pgxpool.Pool{p.pool, p.rooms, p.roomAppends}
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
// with Acquire (the durable append's withRoomLock, marked with HoldsConnection) - and work
// done inside the loop - a publish, a follower lookup, a write per row - is exactly the shape
// that wedges the pool.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.query(ctx, false, sql, args)
}

func (p *Pool) query(ctx context.Context, owner bool, sql string, args []any) (pgx.Rows, error) {
	target, settings, err := p.route(ctx, owner)
	if err != nil {
		return nil, err
	}
	if settings != nil {
		if err := requireStatementRules(ctx, sql); err != nil {
			return nil, err
		}
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return target.queryAtCut(ctx, cut, settings, sql, args)
	}
	if settings != nil {
		return target.queryViewed(ctx, settings, sql, args)
	}
	rows, err := target.pgxFor(ctx).Query(ctx, sql, args...)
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
		return errRow{err: err}
	}
	return p.queryRow(ctx, false, sql, args)
}

func (p *Pool) queryRow(ctx context.Context, owner bool, sql string, args []any) pgx.Row {
	target, settings, err := p.route(ctx, owner)
	if err != nil {
		return errRow{err: err}
	}
	if settings != nil {
		if err := requireStatementRules(ctx, sql); err != nil {
			return errRow{err: err}
		}
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return target.queryRowAtCut(ctx, cut, settings, sql, args)
	}
	if settings != nil {
		return target.queryRowViewed(ctx, settings, sql, args)
	}
	return target.pgxFor(ctx).QueryRow(ctx, sql, args...)
}

// Exec runs a statement on a pooled connection.
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := p.guard(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	target, settings, err := p.route(ctx, false)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if settings != nil {
		if err := requireStatementRules(ctx, sql); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return target.execAtCut(ctx, cut, settings, sql, args)
	}
	if settings != nil {
		return target.execViewed(ctx, settings, sql, args)
	}
	return target.pgxFor(ctx).Exec(ctx, sql, args...)
}

// Acquire takes a pooled connection the caller holds until it releases it.
func (p *Pool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if err := p.refuseOnRequest("Acquire"); err != nil {
		return nil, err
	}
	if err := refuseAtCut(ctx, "Acquire"); err != nil {
		return nil, err
	}
	return p.pgxFor(ctx).Acquire(ctx)
}

// AcquireFunc runs fn with a pooled connection.
func (p *Pool) AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error {
	if err := p.guard(ctx); err != nil {
		return err
	}
	if err := p.refuseOnRequest("AcquireFunc"); err != nil {
		return err
	}
	if err := refuseAtCut(ctx, "AcquireFunc"); err != nil {
		return err
	}
	return p.pgxFor(ctx).AcquireFunc(ctx, fn)
}

// AcquireAllIdle takes every idle connection the pool holds. Under a cut it takes none, as
// Acquire refuses one, and so does a request pool: its only caller is a test with no cut.
func (p *Pool) AcquireAllIdle(ctx context.Context) []*pgxpool.Conn {
	if err := p.guard(ctx); err != nil {
		return nil
	}
	if _, atCut := asof.CutFrom(ctx); atCut || p.request != nil {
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
	if err := p.refuseOnRequest("CopyFrom"); err != nil {
		return 0, err
	}
	if err := refuseAtCut(ctx, "CopyFrom"); err != nil {
		return 0, err
	}
	return p.pgxFor(ctx).CopyFrom(ctx, table, columns, source)
}

// SendBatch runs a batch on a pooled connection.
func (p *Pool) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := p.guard(ctx); err != nil {
		return errBatchResults{err: err}
	}
	target, settings, err := p.route(ctx, false)
	if err != nil {
		return errBatchResults{err: err}
	}
	if settings != nil {
		if err := requireBatchRules(ctx, batch); err != nil {
			return errBatchResults{err: err}
		}
	}
	if cut, ok := asof.CutFrom(ctx); ok {
		return target.sendBatchAtCut(ctx, cut, settings, batch)
	}
	if settings != nil {
		return target.sendBatchViewed(ctx, settings, batch)
	}
	return target.pgxFor(ctx).SendBatch(ctx, batch)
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
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.beginRouted(ctx, pgx.TxOptions{})
}

// BeginTx opens a transaction with options and marks the request as holding one.
func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.beginRouted(ctx, options)
}

func (p *Pool) beginRouted(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	options = effectiveTransactionOptions(options)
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
				return p.begin(ctx, &viewerSettings{PreparedViewer: closedViewer, form: p.request.form}, options, source)
			}
		}
	}
	target, settings, err := p.route(ctx, false)
	if err != nil {
		return nil, err
	}
	if settings == nil {
		source = nil
	}
	return target.begin(ctx, settings, options, source)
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

func (p *Pool) begin(ctx context.Context, settings *viewerSettings, options pgx.TxOptions, source TransactionViewerSource) (pgx.Tx, error) {
	cut, atCut := asof.CutFrom(ctx)
	if atCut {
		if options.BeginQuery != "" {
			return nil, &RefusedAtCutError{Method: "BeginTx with BeginQuery", Cut: cut}
		}
		options.AccessMode = pgx.ReadOnly
	}
	if ctx.Value(transactionViewerAttemptKey{}) != nil {
		ctx = context.WithValue(ctx, transactionViewerAttemptKey{}, struct{}{})
	}
	tx, err := p.beginAttempt(ctx, settings, options, source, cut, atCut)
	var restart *TransactionViewerRestartError
	if !errors.As(err, &restart) {
		return tx, err
	}
	if options.BeginQuery != "" {
		return nil, fmt.Errorf("store: cannot replace a supplied snapshot: %w", err)
	}
	work, cancel := context.WithDeadlineCause(ctx, restart.Deadline, restart.Expired)
	defer cancel()
	for {
		if work.Err() != nil {
			return nil, context.Cause(work)
		}
		if err := restart.AfterRollback(work); err != nil {
			if ctx.Err() == nil && work.Err() != nil {
				return nil, context.Cause(work)
			}
			return nil, err
		}
		sourceContext := context.WithValue(ctx, transactionViewerAttemptKey{}, work)
		resolve := func(_ context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			return source(sourceContext, tx, options)
		}
		tx, err = p.beginAttempt(work, settings, options, resolve, cut, atCut)
		if err != nil && ctx.Err() == nil && work.Err() != nil {
			return nil, context.Cause(work)
		}
		if !errors.As(err, &restart) {
			return tx, err
		}
	}
}

func (p *Pool) beginAttempt(ctx context.Context, settings *viewerSettings, options pgx.TxOptions, source TransactionViewerSource, cut asof.Cut, atCut bool) (pgx.Tx, error) {
	tx, err := beginOn(ctx, p.pgxFor(ctx), options, settings)
	if err != nil {
		return nil, err
	}
	var request *requestTx
	if settings != nil {
		request = &requestTx{Tx: tx}
		if settings.form == asRequestRole {
			request.role = &txRole{}
			request.Tx = p.request.observed(tx, request.role)
		}
		tx = request
	}
	beforeCommit := beforeCommitOf(ctx)
	itemCommit := p.itemClaimCommit()
	if poolguard.Tracked(ctx) || beforeCommit != nil || itemCommit != nil {
		tx = &trackedTx{Tx: tx, release: poolguard.Hold(ctx), beforeCommit: beforeCommit, itemCommit: itemCommit}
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
			err = installViewer(ctx, tx, &viewerSettings{PreparedViewer: viewer, form: settings.form})
		}
		if err != nil {
			rollbackBounded(ctx, tx)
			return nil, fmt.Errorf("store: resolve the transaction viewer: %w", err)
		}
		request.viewerContext, request.viewer = viewerContext, viewer
	}
	if settings != nil {
		if err := observeRequestViewer(ctx, tx, settings.form, beginSQL(options)); err != nil {
			rollbackBounded(ctx, tx)
			return nil, err
		}
	}
	if atCut {
		tx = &cutTx{Tx: tx, cut: cut}
	}
	return tx, nil
}

// BeforeCommit is a step a transaction takes just before COMMIT, inside that transaction.
// An error rolls the transaction back, and Commit returns that error.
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

// beforeCommitOf is the step begin installs on a transaction opened under ctx: its request-write
// steps, in installation order, then its ordinary steps, in installation order.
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

// WithBeforeRequestWriteCommit adds a step on every transaction a store.Pool opens under ctx or a
// context derived from it, before ordinary steps. Steps in this slot run in installation order. An
// independent side effect must use WithoutRequestWriteCommit to omit them without removing
// ordinary steps.
func WithBeforeRequestWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, chainBeforeCommit(earlier, step))
}

// WithoutRequestWriteCommit leaves ordinary before-commit steps on a side effect's context.
func WithoutRequestWriteCommit(ctx context.Context) context.Context {
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, BeforeCommit(nil))
}

// WithBeforeCommit returns ctx carrying step, which every transaction this pool opens under ctx,
// or a context derived from it, takes before it commits (BeforeCommit). A keyed write marks its
// Idempotency-Key committed this way, in the transaction of the write itself (api/request_keys.go).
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
// transaction that writes none of the request's own work: the document rooms' conditional-edit queue takes its
// bookkeeping transaction this way (docs.Service.admitConditionalEdit), since it commits before
// the request's write and a crash between the two must leave the key for the repeat to run rather
// than answer it KEY_COMMITTED for a write nobody made. The writing check's events log opens the
// transaction of each row with it (Store.InsertWritingCheckEvent): the row is the check's record
// of the request's write and no part of that write, so its transaction must not take the step
// that marks the request's key committed.
func WithoutBeforeCommit(ctx context.Context) context.Context {
	return context.WithValue(WithoutRequestWriteCommit(ctx), beforeCommitKey{}, BeforeCommit(nil))
}

// trackedTx clears the caller's mark however the transaction ends, and takes the caller's
// BeforeCommit step before it commits. Callers commit and then run a deferred rollback; the
// release absorbs that second call. Either part may be absent: a context the pool does not track
// has no mark, and one with no step commits as it is.
type trackedTx struct {
	pgx.Tx
	release      func()
	beforeCommit BeforeCommit
	itemCommit   *itemClaimCommit
}

func (t *trackedTx) Commit(ctx context.Context) error {
	defer t.end()
	if (t.beforeCommit != nil || t.itemCommit != nil) && t.Tx.Conn().PgConn().TxStatus() == 'T' {
		if t.beforeCommit != nil {
			if err := t.beforeCommit(ctx, t.Tx); err != nil {
				_ = t.Tx.Rollback(ctx)
				return &BeforeCommitError{Err: err}
			}
		}
		if t.itemCommit != nil {
			if err := t.itemCommit.capture(ctx, t.Tx); err != nil {
				_ = t.Tx.Rollback(ctx)
				return &BeforeCommitError{Err: err}
			}
		}
	}
	if err := t.Tx.Commit(ctx); err != nil {
		return err
	}
	t.end()
	if t.itemCommit != nil {
		t.itemCommit.committed(ctx)
	}
	return nil
}

func (t *trackedTx) Rollback(ctx context.Context) error {
	defer t.end()
	return t.Tx.Rollback(ctx)
}

// end clears the caller's mark, when the pool tracks one.
func (t *trackedTx) end() {
	if t.release != nil {
		t.release()
		t.release = nil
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
