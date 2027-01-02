package store

import (
	"github.com/jackc/pgx/v5/pgxpool"
)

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
	row := func(kind poolKind, pool *pgxpool.Pool) entry {
		return entry{poolTable[kind].Gauge(), poolTable[kind].Name, pool}
	}
	entries := make([]entry, 0, 17)
	for _, request := range p.requests {
		entries = append(entries, entry{RequestRolePoolName, requestPoolName, request.pool})
	}
	entries = append(entries, []entry{
		row(sharedPool, p.pool),
		row(roomsPool, p.rooms),
		row(documentChecksPool, p.documentChecks),
		row(roomAppendsPool, p.roomAppends),
		row(healthPool, p.health),
		{poolTable[hubListener].Gauge(), "", p.listen},
		row(leasesPool, p.leases),
		row(outboxPool, p.outbox),
		row(relayPool, p.relay.Load()),
		row(compactionPool, p.compaction),
		row(horizonPool, p.horizon),
		row(eventWakesPool, p.eventWakes),
		row(textTreesPool, p.textTrees),
		row(indexBuildsPool, p.indexBuilds),
		row(githubGraphQLBulkPool, p.githubGraphQLBulk),
		row(githubGraphQLTargetedPool, p.githubGraphQLTargeted),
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
