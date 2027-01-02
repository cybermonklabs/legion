package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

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

// Rooms is where a document load takes its connection. A load runs while the request that
// triggered it holds an open transaction on this pool - it happens when an anchored write
// stamps its mark in a room nobody has opened yet - and it is deliberately not part of that
// transaction, because the loaded room outlives the request and must not roll back with it. A
// second connection from the shared pool is exactly what deadlocks it (poolguard.ErrNestedAcquire), so
// the loads have their own, opened on demand and closed with this pool: one per store, not one
// per caller who wants to read a document.
func (p *Pool) Rooms() (SeparatePool, error) {
	pool, err := p.separate(&p.rooms, roomsPool, nil)
	return SeparatePool{pool: pool}, err
}

// DocumentChecks is where a read of a document asks for its stored head or stamp, and fetches the
// rows an open room lacks. DocumentChecksPoolSize says what a caller may do with a connection of it.
func (p *Pool) DocumentChecks() (SeparatePool, error) {
	pool, err := p.separate(&p.documentChecks, documentChecksPool, nil)
	return SeparatePool{pool: pool}, err
}

// RoomAppends is where a document room stores its browser updates: a batch of one room's queued
// updates takes a connection here, holds it and the document's advisory lock for one transaction,
// and gives it back (roomAppendsPoolSize says why that cannot deadlock). On a pool of their own
// the appends wait for no request and hold no connection a request could use, and a request
// waits for none of them.
func (p *Pool) RoomAppends() (*pgxpool.Pool, error) {
	return p.separate(&p.roomAppends, roomAppendsPool, nil, closeWhenContextEnds)
}

// listenerPoolSize bounds the pool Listener and Dedicated take their connections from. Two
// connections dial through it - the events outbox's listener and the process's shared listener hub
// (pglisten.Hub, on which the document rooms' room sync, the delivery hub and cmd/dispatch's woken
// background loops are registered, one connection for all of their channels) - and a third, the
// test hooks' (api/test_hooks_fanout.go), in dispatchd-test alone, the build with -tags testhooks
// that production never runs. Each connection is hijacked as its caller gets it, so what one bounds
// is dials in flight, not connections held. Between dials the pool holds only a connection whose
// login outlasted its caller's time (Listener). A caller redialling while another dials waits that
// dial out, which is what a loop that dials and then waits for notifications for the life of the
// process can afford.
const listenerPoolSize = 1

const listenerPoolName = "listener"

// Listener returns one connection of its own for LISTEN, from a one-connection pool opened from the
// shared pool's configuration and hijacked, so it holds no shared connection. The caller closes it.
// Use Dedicated for a production listener so its role and application name are set.
//
// A login goes on after its caller has left. A cancelled caller may be the last one, so the
// connection of its login is closed. A caller whose time ran out comes back, and while logins take
// longer than its limit it can get no other connection than that of its last login, so that one
// stays in the pool for the next caller.
func (p *Pool) Listener(ctx context.Context) (*pgx.Conn, error) {
	if err := p.mayLend(ctx, "Listener"); err != nil {
		return nil, err
	}
	listen, err := p.listenerPool()
	if err != nil {
		return nil, err
	}
	conn, err := listen.Acquire(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			listen.Reset()
		}
		return nil, err
	}
	return conn.Hijack(), nil
}

// Dedicated returns one connection of its own, as Listener does, that pg_stat_activity names
// applicationName, with the process's identity at the end (SessionName). The caller closes it. It is
// outside the nested-acquire guard (poolguard.ErrNestedAcquire) for the reason the other separate
// pools are: a connection that belongs to no shared-pool caller cannot close the cycle the guard
// prevents, so a request holding one of the shared pool's transactions may use one. The hub keeps
// its exact name, which ends with that identity already, because a server of an earlier release
// finds the other servers by its prefix (ListenerApplicationPrefix). Other production listeners
// include the shared pool's application name, if set.
func (p *Pool) Dedicated(ctx context.Context, applicationName string) (*pgx.Conn, error) {
	if err := p.mayLend(ctx, "Dedicated"); err != nil {
		return nil, err
	}
	if kind, known := listenerKind(applicationName); known {
		if err := poolTable[kind].checkRoles(p.roles); err != nil {
			return nil, err
		}
		if kind != hubListener {
			applicationName = p.applicationName(applicationName)
		}
	}
	applicationName = p.SessionName(applicationName)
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

// ListenerConnections counts the production listener rows for all roles: the shared hub and the
// outbox LISTEN. The test hooks' fan-out is not included because only dispatchd-test holds one.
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
// DISPATCH_CONNECTION_BUDGET (cmd/dispatch, collectConnectionBudget). Five kinds of connection are
// not in it. One whose statement still runs 15 s after its connection closes leaves its pool then,
// so the pool can open another. A connection whose session-level advisory lock could not be
// released (duty.FreeSessionLock, duty.FreeSessionUnlock), or whose room append could not be rolled
// back, leaves its pool and is closed within 15 s, and until then the pool can open another. While
// a migration runs, the migration runner's lock watch (pgmigrate's Locking.watchExec) dials a
// connection of its own beside the migration's, to read what the migration's backend waits for, and
// closes it when the migration's statement returns. A concurrent index build that a stopping
// worker process leaves running keeps its backend past the process (buildOutlivingContext): one for
// each of the search and owed index builds, each kept to one at a time by the key the backend
// holds, and up to twice DISPATCH_MEANING_GRAPH_BUILD_CPUS for the meaning graphs, which
// MeaningGraphBuildsKey keeps to the builds of one pass. And each migration run holds one session of
// the runs' shared key through its retry pauses (MigrationRunLockKey). So a deployment declares the
// last three to the infra component's connection budget as process kinds of their own
// (otherProcesses): the lock watch once, since one migration runs at a time, the outlived builds
// four times at the default of one graph build CPU, and the shared key's session once for each run
// that can go at one time.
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

// limitKinds is the row of the pool table of each size fields gives, in the same order.
var limitKinds = [...]poolKind{sharedPool, roomsPool, documentChecksPool, roomAppendsPool, leasesPool, outboxPool, relayPool, compactionPool, textTreesPool, horizonPool, githubGraphQLBulkPool, githubGraphQLTargetedPool}

// fields is every size in s, in the order PoolLimits declares them.
func (s *PoolLimits) fields() []*int32 {
	return []*int32{&s.Shared, &s.Rooms, &s.DocumentChecks, &s.RoomAppends, &s.Leases, &s.Outbox, &s.Relay, &s.Compaction, &s.TextTrees, &s.Horizon, &s.GitHubGraphQLBulk, &s.GitHubGraphQLTargeted}
}

func (s effectivePoolSizes) limits() PoolLimits {
	var limits PoolLimits
	for i, size := range limits.fields() {
		*size = int32(s[limitKinds[i]])
	}
	return limits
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
// every statement of that transaction. The relay marks its own context (conversations.(*Server).RelayIntent) and so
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
// read-only transaction a decorator opens with Conn.BeginRead.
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
func (p *Pool) Compaction() (SeparatePool, error) {
	pool, err := p.separate(&p.compaction, compactionPool, nil)
	return SeparatePool{pool: pool}, err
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
	return (&Pool{pool: pool, roles: p.roles, poolSizes: p.poolSizes, baseAppName: p.baseAppName, identity: p.identity, turns: p.turns}).under(p.decorators)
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

// separate opens the pool held at field on demand (openSeparateLocked) and closes it with the
// shared pool. It refuses from the moment Close begins (ErrPoolClosed). Each caller holds mu for
// the whole check-and-open so two of them cannot open two pools, and one opened after Close would
// be a pool nobody closes.
func (p *Pool) separate(field **pgxpool.Pool, kind poolKind, settings map[string]string, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	return p.openSeparate(field, poolTable[kind], p.poolSizes[kind], settings, configure...)
}

func (p *Pool) listenerPool() (*pgxpool.Pool, error) {
	return p.openSeparate(&p.listen, PoolRow{Name: listenerPoolName, Roles: roles.All}, listenerPoolSize, nil, closeWhenContextEnds)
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
		if err := p.mayLend(ctx, method); err != nil {
			return true, err
		}
		if prepare == nil {
			return true, nil
		}
		return prepare(ctx, conn)
	}
}

func (p *Pool) applicationName(name string) string {
	if p.baseAppName != "" {
		name = p.baseAppName + "/" + name
	}
	return p.SessionName(name)
}

// Identity is what the pool's sessions carry at the end of their application_name (WithIdentity),
// or uuid.Nil.
func (p *Pool) Identity() uuid.UUID { return p.identity }

// SessionName is SessionName under the pool's identity, for a session or a transaction that its
// caller names.
func (p *Pool) SessionName(name string) string { return SessionName(name, p.identity) }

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
