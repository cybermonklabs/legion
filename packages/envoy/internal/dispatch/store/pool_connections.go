package store

import (
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/metrics"
)

// PoolConnectionsMetric is the gauge of every open pool's connections, by the pool's name as
// PoolAcquireMetric names it and by state: acquired, idle, constructing, and max, the pool's size.
const PoolConnectionsMetric = "envoy_dispatch_db_pool_connections"

// RegistryPoolName is the name the server process registry's pool (processes.Register) is counted
// under in PoolConnectionsMetric.
const RegistryPoolName = "process registry"

// countedPool is one pool PoolConnectionsMetric reads, under name.
type countedPool struct {
	name string
	pool *pgxpool.Pool
}

// ObserveConnections registers PoolConnectionsMetric on registry, read on each scrape from
// pgxpool's Stat of the shared pool and of each separate pool opened by then, and of each pool
// handed to Track and not untracked: a pool not opened has no series. cmd/dispatch calls it once,
// before the process serves.
func (p *Pool) ObserveConnections(registry *metrics.Registry) {
	registry.NewGaugeSetFunc(PoolConnectionsMetric,
		"Connections of each database pool this process opened, by pool and by state: acquired, idle, constructing, and max, the pool's size",
		p.connectionSamples)
}

// Track counts pool, which another package opened from Config, under name in
// PoolConnectionsMetric, until the returned untrack runs; its owner untracks it before it closes
// it.
func (p *Pool) Track(name string, pool *pgxpool.Pool) (untrack func()) {
	counted := &countedPool{name: name, pool: pool}
	p.mu.Lock()
	p.counted = append(p.counted, counted)
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.counted = slices.DeleteFunc(p.counted, func(other *countedPool) bool { return other == counted })
	}
}

// connectionSamples is PoolConnectionsMetric's series: four for each pool counted now.
func (p *Pool) connectionSamples() []metrics.GaugeSample {
	p.mu.Lock()
	pools := append([]*countedPool{{name: SharedPoolName, pool: p.pool}}, p.counted...)
	p.mu.Unlock()
	samples := make([]metrics.GaugeSample, 0, 4*len(pools))
	for _, counted := range pools {
		stat := counted.pool.Stat()
		for _, state := range []struct {
			name  string
			value int32
		}{
			{"acquired", stat.AcquiredConns()},
			{"idle", stat.IdleConns()},
			{"constructing", stat.ConstructingConns()},
			{"max", stat.MaxConns()},
		} {
			samples = append(samples, metrics.GaugeSample{
				Labels: [][2]string{{"pool", counted.name}, {"state", state.name}},
				Value:  int64(state.value),
			})
		}
	}
	return samples
}
