package store

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

// Stat reports the pool's current connection counts.
func (p *Pool) Stat() *pgxpool.Stat { return p.pool.Stat() }

// StatFor reports the current connection counts of the pool that a statement sent under ctx runs on.
func (p *Pool) StatFor(ctx context.Context) *pgxpool.Stat { return p.pgxFor(ctx).Stat() }

// AcquireDuration is how long every acquire so far took on the pools that statements sent to pools under
// ctx run on, each of them counted once.
func AcquireDuration(ctx context.Context, pools ...*Pool) time.Duration {
	var total time.Duration
	counted := make([]*pgxpool.Pool, 0, len(pools))
	for _, pool := range pools {
		if runs := pool.pgxFor(ctx); !slices.Contains(counted, runs) {
			counted = append(counted, runs)
			total += runs.Stat().AcquireDuration()
		}
	}
	return total
}

// PoolStats is one open pool's connection counts and the cancels of its statements. Cancels is nil
// until the pool has opened a connection, and on a pool that keeps pgx's close
// (AbortedStatementBound): health, room-appends, listen and leases. Places is nil on a pool other than the
// shared one at which no request has waited for a connection, and to which none goes on.
type PoolStats struct {
	Name    string
	Stat    *pgxpool.Stat
	Cancels *StatementCancels
	Places  *connwait.PlaceCounts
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
	entries := make([]entry, 0, 18)
	for _, request := range p.requests {
		entries = append(entries, entry{"request-role", requestPoolName, request.pool})
	}
	entries = append(entries, []entry{
		{"requests", poolTable[sharedPool].Name, p.pool},
		{"live", poolTable[livePool].Name, p.live.Load()},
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
			stats = append(stats, PoolStats{Name: entry.name, Stat: entry.pool.Stat(), Cancels: p.cancels.read(entry.configured), Places: p.tracing.places.counts(entry.pool)})
		}
	}
	return stats
}

// ConnectionUse is how many connections of the shared, live pages', document-rooms, document-checks and
// room-appends pools are in use, and how many those pools have taken back since they opened, whether returned or
// discarded. The health probe's pool is left out: it is how a caller asks whether the database
// answers.
type ConnectionUse struct {
	InUse    int32
	Returned int64
}

// Use reports connection use across this pool, its request pools, the live pages' pool and the document pools.
func (p *Pool) Use() ConnectionUse {
	p.mu.Lock()
	pools := []*pgxpool.Pool{p.pool, p.live.Load(), p.rooms, p.documentChecks, p.roomAppends}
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
