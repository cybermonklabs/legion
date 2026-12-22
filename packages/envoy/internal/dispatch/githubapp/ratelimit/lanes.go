package ratelimit

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// GraphQLLanePoolSize is the most connections each GraphQL lane's pool opens. Dispatch's
// github_rate_reading logs show three active installations of its GitHub App, and each lane
// reserves a connection for each of them, plus one spare, out of the 64 connections a process
// gives its requests: the shared pool keeps the rest (store.SharedPoolSize). Local waiters for the
// same installation use no connection.
const GraphQLLanePoolSize = 4

// TargetedGraphQLPurpose and BulkGraphQLPurpose are the pools of the two GraphQL lanes
// (GraphQLLanes): targeted reads (githubapp.GraphQLTargeted) and bulk reads (githubapp.GraphQLBulk)
// each take a connection of their own lane's. A test process's connection budget keeps each at one
// connection: a query takes one slot connection, and checks or records a GitHub cooldown on the
// shared pool.
var (
	TargetedGraphQLPurpose = store.Purpose{Name: "GitHub targeted GraphQL", Size: GraphQLLanePoolSize, MinSize: 1, ApplicationName: "dispatch-github-graphql-targeted"}
	BulkGraphQLPurpose     = store.Purpose{Name: "GitHub bulk GraphQL", Size: GraphQLLanePoolSize, MinSize: 1, ApplicationName: "dispatch-github-graphql-bulk"}
)

const (
	graphQLTargetedLane = iota
	graphQLBulkLane
)

var graphQLLaneNames = [...]string{"targeted", "bulk"}

// GraphQLLanes serializes a process's GitHub GraphQL reads, one at a time for each installation in
// each lane (TakeGraphQLSlot), across the process and across every process on the database. It
// holds the process's local gates and the two lanes' pools, which it declares beside the shared
// pool and closes (Close). A process declares one and gives it to every Store it makes (New), so
// all its clients wait on the same local gates whatever Store they hold.
type GraphQLLanes struct {
	// pools are the lanes' pools, by lane, each opened at its first slot.
	pools [2]*store.PurposePool
	// mu guards the local gates, the holders, the wait counter and closed, and is held over each
	// open of a lane's pool, so no pool opens once Close has begun.
	mu      sync.Mutex
	slots   map[graphQLSlotKey]chan struct{}
	holders [2][GraphQLLanePoolSize]int64
	waits   *metrics.Counter
	closed  bool
}

// NewGraphQLLanes declares the two lanes' pools beside base, at the sizes budget gives them
// (store.Budget.Of), opening neither.
func NewGraphQLLanes(base *store.Pool, budget store.Budget) *GraphQLLanes {
	return &GraphQLLanes{pools: [...]*store.PurposePool{
		graphQLTargetedLane: store.NewPurposePool(base, budget.Of(TargetedGraphQLPurpose)),
		graphQLBulkLane:     store.NewPurposePool(base, budget.Of(BulkGraphQLPurpose)),
	}}
}

// Close closes both lanes' pools, each once every connection of it in use has come back; a slot
// asked for from the moment it begins is refused (store.ErrPoolClosed), in either lane, while the
// close of the other lane's pool still waits.
func (l *GraphQLLanes) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	for _, pool := range l.pools {
		pool.Close()
	}
}

// RegisterMetrics exposes observations of a full lane at connection acquisition.
func (l *GraphQLLanes) RegisterMetrics(registry *metrics.Registry) {
	waits := registry.NewCounter("envoy_dispatch_github_graphql_pool_waits_total",
		"GraphQL requests that found all connections in their lane checked out before acquisition.")
	for _, name := range graphQLLaneNames {
		waits.Add(0, [2]string{"lane", name})
	}
	l.mu.Lock()
	l.waits = waits
	l.mu.Unlock()
}

func (l *GraphQLLanes) noteWait(ctx context.Context, lane int, installation int64) {
	l.mu.Lock()
	holders, waits := l.holders[lane], l.waits
	l.mu.Unlock()
	name := graphQLLaneNames[lane]
	if waits != nil {
		waits.Inc([2]string{"lane", name})
	}
	active := slices.DeleteFunc(holders[:], func(id int64) bool { return id == 0 })
	slog.WarnContext(ctx, "dispatch: GitHub GraphQL lane is full", "lane", name, "installation", installation, "holding_installations", active)
}

func (l *GraphQLLanes) track(lane int, installation int64) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	// This request already acquired a connection. Each other holder clears its entry before
	// returning its connection, so at least one entry is free.
	index := slices.Index(l.holders[lane][:], 0)
	l.holders[lane][index] = installation
	return index
}

func (l *GraphQLLanes) forget(lane, index int) {
	l.mu.Lock()
	l.holders[lane][index] = 0
	l.mu.Unlock()
}

type graphQLSlotKey struct {
	installation int64
	bulk         bool
}

// localSlot returns a process-local gate. Only a known GitHub installation gets a gate.
func (l *GraphQLLanes) localSlot(key graphQLSlotKey) chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	slot := l.slots[key]
	if slot == nil {
		if l.slots == nil {
			l.slots = make(map[graphQLSlotKey]chan struct{})
		}
		slot = make(chan struct{}, 1)
		l.slots[key] = slot
	}
	return slot
}

const graphQLSlotSQLKey = `hashtextextended('dispatch/github/graphql:' || $1::bigint::text || ':' || $2::boolean::text, 0)`

// TakeGraphQLSlot takes a local gate before it acquires a session and takes the cross-process
// advisory lock. A local waiter uses no session, so one installation cannot fill a lane's pool.
// The caller defers release until it has processed its GitHub response.
func (l *GraphQLLanes) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (release func(), err error) {
	local := l.localSlot(graphQLSlotKey{installation, bulk})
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
	lane := graphQLTargetedLane
	if bulk {
		lane = graphQLBulkLane
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, store.ErrPoolClosed
	}
	pool, err := l.pools[lane].Open()
	l.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if stats := pool.Stat(); stats.AcquiredConns() >= stats.MaxConns() {
		l.noteWait(ctx, lane, installation)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	index := l.track(lane, installation)
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(`+graphQLSlotSQLKey+`)`, installation, bulk); err != nil {
		// Cancellation can race the server granting the lock. Do not reuse that session.
		cleanup, cancel := duty.LeaseCall()
		defer cancel()
		l.forget(lane, index)
		return nil, errors.Join(err, conn.Hijack().Close(cleanup))
	}
	return func() {
		defer func() { <-local }()
		l.forget(lane, index)
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock(`+graphQLSlotSQLKey+`)`, installation, bulk); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
			slog.Warn("dispatch: release the GitHub GraphQL slot", "installation", installation, "bulk", bulk, "error", err)
		}
	}, nil
}
