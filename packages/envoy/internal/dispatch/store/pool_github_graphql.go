package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Dispatch's github_rate_reading logs show three active installations of its GitHub App.
// Each lane reserves a connection for each of those installations, plus one spare, from the
// existing shared budget. Local waiters for the same installation use no connection.
const githubGraphQLLanePoolSize = 4

// githubGraphQLPool supplies sessions for one lane. Cooldown queries use the shared pool.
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
	slot := advisorystore.LockGitHubGraphQLSlot(installation, bulk)
	if _, err := slot.Exec(ctx, conn); err != nil {
		p.forgetGraphQLConnection(lane, index)
		err = duty.CloseSession(conn.Conn(), err)
		conn.Release()
		return nil, err
	}
	return func() {
		defer func() { <-local }()
		p.forgetGraphQLConnection(lane, index)
		if err := duty.FreeSessionUnlock(conn, slot.Unlock()); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
			slog.Warn("dispatch: release the GitHub GraphQL slot", "installation", installation, "bulk", bulk, "error", err)
		}
	}, nil
}
