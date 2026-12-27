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
	pool                    *pgxpool.Pool
	mu                      sync.Mutex
	rooms                   *pgxpool.Pool
	roomAppends             *pgxpool.Pool
	health                  *pgxpool.Pool
	healthRetirements       int
	healthRetirementsDone   sync.WaitGroup
	listen                  *pgxpool.Pool
	leases                  *pgxpool.Pool
	leaseCallers            *LeaseCallers
	leaseExit               time.Time
	outbox                  *pgxpool.Pool
	compaction              *pgxpool.Pool
	textTrees               *pgxpool.Pool
	horizon                 *pgxpool.Pool
	githubGraphQLBulk       *pgxpool.Pool
	githubGraphQLTargeted   *pgxpool.Pool
	githubGraphQLSlots      map[graphQLSlotKey]chan struct{}
	githubGraphQLHolders    [2][githubGraphQLLanePoolSize]int64
	githubGraphQLWaits      *metrics.Counter
	relay                   atomic.Pointer[pgxpool.Pool]
	ensuredTextTreeVersions *ensuredVersions
	sizes                   PoolSizes
	closed                  bool
	healthClosed            bool
}

func NewPool(pool *pgxpool.Pool) *Pool {
	return &Pool{pool: pool, sizes: productionPoolSizes}
}

func (p *Pool) textTreeVersions() *ensuredVersions {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ensuredTextTreeVersions == nil {
		p.ensuredTextTreeVersions = &ensuredVersions{versions: map[int]struct{}{}}
	}
	return p.ensuredTextTreeVersions
}

func (p *Pool) Sizes() PoolSizes { return p.sizes }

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
	return p.separate(&p.rooms, p.sizes.Rooms, "document rooms", roomsApplicationName, nil)
}

func (p *Pool) RoomAppends() (*pgxpool.Pool, error) {
	return p.separate(&p.roomAppends, p.sizes.RoomAppends, "document room appends", roomAppendsApplicationName, nil)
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

func (p *Pool) Dedicated(ctx context.Context, applicationName string) (*pgx.Conn, error) {
	if err := refuseAtCut(ctx, "Dedicated"); err != nil {
		return nil, err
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

const LeasePoolSize = 50

func (p *Pool) Leases() (*LeaseCallers, error) {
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

type LeaseCallers struct {
	pool     LeasePool
	mu       sync.Mutex
	reserved []string
}

func (c *LeaseCallers) For(name string) (*LeasePool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.Contains(c.reserved, name) {
		return nil, fmt.Errorf("%q has reserved a connection of the lease pool already: each caller that can hold one while another does reserves a name of its own", name)
	}
	c.reserved = append(c.reserved, name)
	return &c.pool, nil
}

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

func (c *LeaseCallers) Reserved() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reserved)
}

func (c *LeaseCallers) Complete() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reserved) == LeasePoolSize {
		return nil
	}
	return fmt.Errorf("%d callers reserved a connection of the lease pool and it has %d: it holds one connection per caller that can be inside a lease or a hold statement at the same moment, so a caller added here is a connection added in store.LeasePoolSize; reserved: %s",
		len(c.reserved), LeasePoolSize, strings.Join(c.reserved, ", "))
}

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

const outboxPoolSize = 2

const registryPoolSize = 1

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

const HNSWFreezeConnections = 1

// HealthRetirementConnections is the health retirement allowance (healthRetirementAllowance) as
// ConnectionsPerProcess counts it: backends of failed health connections still closing beside the
// health pool's own, which no pool's size holds, so no pool's gauge carries them.
const HealthRetirementConnections = healthRetirementAllowance

const ConnectionsPerProcess = sharedPoolSize + RoomsPoolSize + roomAppendsPoolSize + healthPoolSize + healthRetirementAllowance + LeasePoolSize + outboxPoolSize + relayPoolSize + compactionPoolSize + textTreePoolSize + registryPoolSize + horizonPoolSize + ListenerConnections + HNSWFreezeConnections + 2*githubGraphQLLanePoolSize

type PoolSizes struct {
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

var productionPoolSizes = PoolSizes{
	Shared: sharedPoolSize, Rooms: RoomsPoolSize, RoomAppends: roomAppendsPoolSize, Leases: LeasePoolSize,
	Outbox: outboxPoolSize, Relay: relayPoolSize, Compaction: compactionPoolSize, TextTrees: textTreePoolSize,
	Horizon:           horizonPoolSize,
	GitHubGraphQLBulk: githubGraphQLLanePoolSize, GitHubGraphQLTargeted: githubGraphQLLanePoolSize,
}

var minimumPoolSizes = PoolSizes{Shared: 2, Rooms: 1, RoomAppends: 1, Leases: 4, Outbox: 1, Relay: 1, Compaction: 1, TextTrees: 1, Horizon: 1, GitHubGraphQLBulk: 1, GitHubGraphQLTargeted: 1}

const testHooksListenerConnections = 1

const ConnectionsPerTestProcess = ConnectionsPerProcess + testHooksListenerConnections

const unscaledConnections = healthPoolSize + healthRetirementAllowance + registryPoolSize + ListenerConnections + testHooksListenerConnections + HNSWFreezeConnections

func MinBudget() int { return unscaledConnections + minimumPoolSizes.total() }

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

func (s *PoolSizes) fields() []*int32 {
	return []*int32{&s.Shared, &s.Rooms, &s.RoomAppends, &s.Leases, &s.Outbox, &s.Relay, &s.Compaction, &s.TextTrees, &s.Horizon, &s.GitHubGraphQLBulk, &s.GitHubGraphQLTargeted}
}

func (s PoolSizes) total() int {
	total := 0
	for _, size := range s.fields() {
		total += int(*size)
	}
	return total
}

func (p *Pool) Outbox() (*Pool, error) {
	opened, err := p.separate(&p.outbox, p.sizes.Outbox, "events outbox", "", nil)
	if err != nil {
		return nil, err
	}
	return NewPool(opened), nil
}

const relayPoolSize = 4

const relayApplicationName = "dispatch-relay"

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
	return p.separate(&p.compaction, p.sizes.Compaction, "document compaction", compactionApplicationName, nil)
}

const compactionApplicationName = "dispatch-compaction"

const textTreePoolSize = 2

const TextTreeStatementTimeout = time.Minute

var textTreeSessionSettings = map[string]string{
	"statement_timeout": strconv.FormatInt(StatementTimeout(TextTreeStatementTimeout).Milliseconds(), 10),
}

func (p *Pool) TextTrees() (*Pool, error) {
	opened, err := p.separate(&p.textTrees, p.sizes.TextTrees, "display tree fill", "", textTreeSessionSettings)
	if err != nil {
		return nil, err
	}
	wrapped := NewPool(opened)
	wrapped.ensuredTextTreeVersions = p.textTreeVersions()
	return wrapped, nil
}

const horizonPoolSize = 2

func (p *Pool) Horizon() (*pgxpool.Pool, error) {
	return p.separate(&p.horizon, p.sizes.Horizon, "event horizon", "", nil)
}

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

func (p *Pool) separate(field **pgxpool.Pool, size int32, name, applicationName string, settings map[string]string) (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	return p.openSeparateLocked(field, size, name, applicationName, settings)
}

func (p *Pool) healthPool() (*pgxpool.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.healthClosed {
		return nil, ErrPoolClosed
	}
	return p.openSeparateLocked(&p.health, healthPoolSize, "health probe", healthApplicationName, nil, func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	})
}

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
