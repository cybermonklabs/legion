package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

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
	identity    uuid.UUID
	turns       *turnQueue
	// onPgError is the shared pool's handler of a Postgres error before WithIdleSessionEnded's report, which names the pool,
	// so that each separate pool reports under its own name (ConfigNamed).
	onPgError        pgconn.PgErrorHandler
	idleSessionEnded func(EndedSession)
	tracing          poolTracing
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

// Conn is what a Pool sends its statements through. BeginTx opens each transaction as the type that
// records what it wrote (classedTx), so a decorator that wraps the transaction wraps it outside the
// record. BeginRead opens a read-only transaction of the same type on the pgx pool the Pool wraps, never
// the delivery relay's, that marks no hold and takes no BeforeCommit step. On a request pool a
// transaction carries the reader and the role that its context names, and the server's own work opens it
// on the system pool. PlanTxStatement takes a transaction of this pool, so a decorator that binds the
// text of a transaction's statements binds its text too. CheckContext refuses method, by which the pool
// is about to hand out a connection that sends what its holder writes, under a context the decorator
// does not let such a connection serve.
type Conn interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
	SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
	SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults
	SendTxBatchUnnamed(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults
	PlanTxStatement(ctx context.Context, tx pgx.Tx, bound time.Duration, sql string, args []any, open ...int) (*PlannedStatement, error)
	BeginTx(ctx context.Context, options BeginOptions) (pgx.Tx, error)
	BeginRead(ctx context.Context) (pgx.Tx, error)
	CheckContext(ctx context.Context, method string) error
}

// BeginOptions is what a Pool asks its Conn for in a transaction. Settings, where it is not empty, goes in
// one message behind the begin, and may end in a comment. AcquireWait, where it is not 0, is the longest
// wait for the connection, which the begin does not share. Snapshot asks for a transaction with the
// refusals of a Snapshot. Import, where it is not empty, is the id of an exported snapshot, which the
// transaction takes as its own in the message of its begin.
type BeginOptions struct {
	pgx.TxOptions
	Settings    string
	AcquireWait time.Duration
	Snapshot    bool
	Import      string
}

func (o BeginOptions) begins(viewer *viewerSettings) pgx.TxOptions {
	begin := o.TxOptions
	if o.Import == "" && o.Settings == "" && viewer == nil {
		return begin
	}
	query := beginText(begin)
	if o.Import != "" {
		query += "; set transaction snapshot " + QuoteLiteral(o.Import)
	}
	if o.Settings != "" {
		query += "; " + o.Settings
	}
	if viewer != nil {
		if o.Settings != "" {
			query += "\n"
		}
		query += "; " + viewer.literalStatement()
	}
	begin.BeginQuery = query
	return begin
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

//carry:part pool_calls.go

func (c baseConn) BeginTx(ctx context.Context, options BeginOptions) (pgx.Tx, error) {
	if err := refuseBeginOptions(options.TxOptions); err != nil {
		return nil, err
	}
	target, viewer, source, err := c.p.routeTransaction(ctx, options.TxOptions)
	if err != nil {
		return nil, err
	}
	return target.begin(ctx, options, viewer, source)
}

func (p *Pool) begin(ctx context.Context, options BeginOptions, viewer *viewerSettings, source TransactionViewerSource) (pgx.Tx, error) {
	var committed func()
	if options.AccessMode != pgx.ReadOnly {
		var err error
		if committed, err = beforeWrite(ctx); err != nil {
			return nil, err
		}
	}
	attempt := func(ctx context.Context, source TransactionViewerSource) (pgx.Tx, error) {
		return p.beginAttempt(ctx, options, viewer, source, committed)
	}
	if options.Import != "" {
		tx, err := attempt(ctx, source)
		var restart *TransactionViewerRestartError
		if errors.As(err, &restart) {
			return nil, fmt.Errorf("store: cannot replace a supplied snapshot: %w", err)
		}
		return tx, err
	}
	return restartingViewer(ctx, source, attempt)
}

func (p *Pool) beginAttempt(ctx context.Context, options BeginOptions, viewer *viewerSettings, source TransactionViewerSource, committed func()) (pgx.Tx, error) {
	state := &transactionState{
		fenceStep: FenceStepOf(ctx), beforeCommit: beforeCommitOf(ctx), turnRequest: turnRequestOf(ctx),
		committed: committed, readOnly: options.AccessMode == pgx.ReadOnly, snapshot: options.Snapshot,
	}
	state.runUnder(p.request, viewer)
	class, err := state.admittedSettings(options.Settings)
	if err != nil {
		return nil, err
	}
	conn, err := p.acquireToBegin(ctx, options)
	if err != nil {
		return nil, err
	}
	tx, err := beginOn(ctx, conn, options.begins(viewer), state)
	if err != nil {
		return nil, err
	}
	state.forget = watchOpened(ctx, conn.Conn(), state.readOnly)
	state.release = poolguard.Hold(ctx)
	state.record(options.Settings, class)
	if viewer == nil {
		return tx, nil
	}
	if err := state.root.takeViewer(ctx, options.TxOptions, viewer, source); err != nil {
		RollbackDetached(ctx, tx)
		return nil, err
	}
	return tx, nil
}

func (p *Pool) acquireToBegin(ctx context.Context, options BeginOptions) (*pgxpool.Conn, error) {
	pool := p.pgxFor(ctx)
	if acquireCtx, _ := ctx.Value(acquireBoundKey{}).(context.Context); acquireCtx != nil {
		return checkedConnOf(ctx, pool, func() (*pgxpool.Conn, error) { return acquireAtOnce(ctx, acquireCtx, pool) })
	}
	if options.AcquireWait == 0 {
		return checkedConn(ctx, pool)
	}
	waiting, stopWaiting := context.WithTimeout(ctx, options.AcquireWait)
	defer stopWaiting()
	return checkedConnOf(ctx, pool, func() (*pgxpool.Conn, error) { return pool.Acquire(waiting) })
}

func (c baseConn) BeginRead(ctx context.Context) (pgx.Tx, error) {
	target, viewer, err := c.p.route(ctx)
	if err != nil {
		return nil, err
	}
	return target.beginStatement(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}, viewer, "begin read only")
}

func beginOn(ctx context.Context, conn *pgxpool.Conn, options pgx.TxOptions, state *transactionState) (pgx.Tx, error) {
	inner, err := conn.BeginTx(ctx, options)
	if err != nil {
		conn.Release()
		return nil, err
	}
	state.releaseConn = conn.Release
	return newClassedTx(ctx, inner, state), nil
}

func beginText(options pgx.TxOptions) string {
	var sent pgx.Batch
	sent.BeginTx(options)
	return sent.QueuedQueries[0].SQL
}

func (baseConn) CheckContext(context.Context, string) error { return nil }

func (p *Pool) mayLend(ctx context.Context, method string) error {
	if err := p.refuseOnRequest(method); err != nil {
		return err
	}
	return p.conn.CheckContext(ctx, method)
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

// requestPartSize is the most connections that the request pool takes of the shared pool of a process
// that serves callers. Few reads of a request run there: the system pool keeps the rest, for every
// other statement of a request and for the server's own work.
const requestPartSize = 4

// sharedPartFloor is the fewest connections of each part of a shared pool.
const sharedPartFloor = 2

// systemPartFloor is the fewest connections of the system pool: the meaning graphs build there, and a
// pass of them leaves graphPassReserve connections to all other callers.
const systemPartFloor = graphPassReserve + 1

// divideShared divides the shared pool of a process that runs set into the request pool and the
// system pool. A process that serves no caller keeps the request pool at its floor: it does its own
// work on the system pool, and a statement that reaches its request pool still runs under row
// security.
func divideShared(set roles.Set, shared int) (request, system int) {
	request = sharedPartFloor
	if set.Has(roles.API) || set.Has(roles.Rooms) {
		request = max(sharedPartFloor, min(requestPartSize, shared-systemPartFloor))
	}
	return request, shared - request
}

// SharedParts is how many connections of p's shared pool a request pool and the owner's pool beside
// it each take. Open gives the owner's pool its part under WithSystemPart, and else the whole size.
func (p *Pool) SharedParts() (request, system int) {
	return divideShared(p.roles, p.poolSizes[sharedPool])
}

// SharedPartsFor is SharedParts of a process that runs set with the pool sizes sizes.
func SharedPartsFor(set roles.Set, sizes PoolSizes) (request, system int) {
	return divideShared(set, sizes.effective(set)[sharedPool])
}

//carry:part pool_github_graphql.go

//carry:part pool_separate.go

//carry:part pool_health.go

// ErrPoolClosed is a connection asked for after the pool was released.
var ErrPoolClosed = errors.New("connection pool is closed")

//carry:part pool_separate.go

//carry:part pool_health.go

//carry:part pool_separate.go

//carry:part pool_leases.go

//carry:part pool_separate.go

//carry:part pool_github_graphql.go

//carry:part pool_separate.go

//carry:part pool_github_graphql.go

//carry:part pool_separate.go

//carry:part pool_health.go

//carry:part pool_separate.go

//carry:part pool_leases.go

// Close closes the shared pool and its separate pools. It waits for acquired connections to
// come back, except for cancelled lease callbacks still running at the armed exit deadline.
// HealthyOn answers while Close waits, because Close closes the health probe's pool last and then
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

// Config returns a copy of the pool's configuration.
func (p *Pool) Config() *pgxpool.Config { return p.pool.Config() }

// ConfigNamed is Config for a pool or a connection of its own, which reports each of its sessions that Postgres ends for
// sitting idle in a transaction (WithIdleSessionEnded) and counts the cancels of its statements (StatementCancels) under
// name, and reports its acquires (WithAcquireWaits) under the name its gauges carry.
func (p *Pool) ConfigNamed(name string) *pgxpool.Config {
	config := p.pool.Config()
	if p.idleSessionEnded != nil {
		config.ConnConfig.OnPgError = reportingIdleSessionEnds(name, p.onPgError, p.idleSessionEnded)
	}
	if p.tracing.waits != nil {
		config.ConnConfig.Tracer = p.tracing.named(name)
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
// reading Stats, so scraping it opens no connection. p is "requests", also beside a request pool,
// which is "request-role".
func (p *Pool) Stats() []PoolStats {
	p.mu.Lock()
	type entry struct {
		name       string
		configured string
		pool       *pgxpool.Pool
	}
	entries := make([]entry, 0, 17)
	for _, request := range p.requests {
		entries = append(entries, entry{"request-role", requestPoolName, request.pool})
	}
	entries = append(entries, []entry{
		{"requests", poolTable[sharedPool].Name, p.pool},
		{"rooms", poolTable[roomsPool].Name, p.rooms},
		{"document-checks", poolTable[documentChecksPool].Name, p.documentChecks},
		{"room-appends", poolTable[roomAppendsPool].Name, p.roomAppends},
		{HealthPoolName, poolTable[healthPool].Name, p.health},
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

//carry:part pool_calls.go

// Begin opens a transaction and marks the request as holding one. Under the context of a request
// whose client has ended it, the transaction's Rollback rolls back on a context of its own
// (Rollback), and its Commit answers CommitNotSentError after the same rollback, so the
// connection is kept; a write detached from the request (context.WithoutCancel), whose own
// context does not end, commits. The transactions of BeginTx, BeginSet and Snapshot end by the same rule.
func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.BeginTx(ctx, BeginOptions{})
}

// BeginTx opens a transaction with options and marks the request as holding one.
func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.BeginTx(ctx, BeginOptions{TxOptions: options})
}

// ErrAcquireWait reports that the pool waited for capacity or made a connection.
var ErrAcquireWait = errors.New("pool acquisition waited or created a connection")

type acquireBoundKey struct{}

// WithAcquireBound answers a context whose transactions wait for a connection with acquireCtx.
// A pool wait releases the connection without beginning, and answers ErrAcquireWait, also where
// acquireCtx ends during the wait. An acquireCtx that has ended before answers its own error.
func WithAcquireBound(ctx, acquireCtx context.Context) context.Context {
	return context.WithValue(ctx, acquireBoundKey{}, acquireCtx)
}

func acquireAtOnce(ctx, acquireCtx context.Context, pool *pgxpool.Pool) (*pgxpool.Conn, error) {
	if err := acquireCtx.Err(); err != nil {
		return nil, err
	}
	waited := pool.Stat().EmptyAcquireCount()
	conn, err := pool.Acquire(acquireCtx)
	if err != nil {
		if ctx.Err() == nil && acquireCtx.Err() != nil {
			err = errors.Join(ErrAcquireWait, err)
		}
		return nil, err
	}
	if err := acquireCtx.Err(); err != nil {
		conn.Release()
		return nil, err
	}
	// The counter also includes other callers. Refresh when any wait overlaps
	// this acquisition. Health pings and scheduling delays do not increment it.
	if pool.Stat().EmptyAcquireCount() != waited {
		conn.Release()
		return nil, ErrAcquireWait
	}
	return conn, nil
}

// BeginSet opens a transaction as BeginTx does and sends settings, such as StatementTimeoutSetting's,
// in one message behind the begin, so each bound that they set holds from the start. settings is judged
// as a statement of the transaction is.
func (p *Pool) BeginSet(ctx context.Context, options pgx.TxOptions, settings string) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.BeginTx(ctx, BeginOptions{TxOptions: options, Settings: settings})
}
