package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openMeasuredStore(t *testing.T) (*Pool, *metrics.Registry) {
	t.Helper()
	registry := metrics.New()
	dsn := openEmptyTestStore(t).Pool.Config().ConnString()
	return openRolePoolStore(t, dsn, WithAcquireWaits(registry)).Pool, registry
}

func acquireSample(t *testing.T, registry *metrics.Registry, series string) float64 {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(PoolAcquireMetric)), "\n") {
		if value, found := strings.CutPrefix(line, PoolAcquireMetric+series+" "); found {
			read, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			return read
		}
	}
	return 0
}

type waitSeen struct {
	context.Context
	once  sync.Once
	began chan struct{}
}

func (w *waitSeen) Done() <-chan struct{} {
	w.once.Do(func() { close(w.began) })
	return w.Context.Done()
}

func takeAndGiveBack(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	conn.Release()
}

// A caller of a pool whose one connection is held is observed to wait at least as long as the
// connection stayed held after its acquire began, and a caller that gives up is observed too. An
// acquire of a free connection is observed as no wait: most of 50 end in the smallest bucket.
func TestAWaitForAPooledConnectionIsObservedAtItsLength(t *testing.T) {
	t.Parallel()
	pool, registry := openMeasuredStore(t)
	health, err := pool.healthPool()
	if err != nil {
		t.Fatalf("open the health pool: %v", err)
	}
	takeAndGiveBack(t, health)
	count, sum := `_count{pool="health"}`, `_sum{pool="health"}`
	smallest := `_bucket{pool="health",le="0.005"}`

	free := acquireSample(t, registry, smallest)
	for range 50 {
		takeAndGiveBack(t, health)
	}
	if got := acquireSample(t, registry, count); got != 51 {
		t.Fatalf("51 acquires of a free connection added %g observations", got)
	}
	if got := acquireSample(t, registry, smallest) - free; got < 25 {
		t.Errorf("%g of 50 acquires of a free connection were observed at 5 ms or less, want most", got)
	}

	holder, err := health.Acquire(context.Background())
	if err != nil {
		t.Fatalf("hold the health pool's one connection: %v", err)
	}
	before := acquireSample(t, registry, sum)
	waiting := &waitSeen{Context: context.Background(), began: make(chan struct{})}
	got := make(chan error, 1)
	go func() {
		conn, err := health.Acquire(waiting)
		if err == nil {
			conn.Release()
		}
		got <- err
	}()
	testwait.Receive(t, "the second acquire to begin", waiting.began)
	const held = 60 * time.Millisecond
	testwait.Span(t, held, "the hold is the wait that the second acquire must be observed at")
	holder.Release()
	if err := testwait.Receive(t, "the second acquire to take the released connection", got); err != nil {
		t.Fatalf("the second acquire: %v", err)
	}
	if waited := acquireSample(t, registry, sum) - before; waited < held.Seconds() {
		t.Errorf("an acquire behind a connection held for %s was observed at %g s", held, waited)
	}

	holder, err = health.Acquire(context.Background())
	if err != nil {
		t.Fatalf("hold the health pool's one connection again: %v", err)
	}
	defer holder.Release()
	observed := acquireSample(t, registry, count)
	gaveUp, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := health.Acquire(gaveUp); err == nil {
		t.Fatal("an acquire on a canceled context succeeded")
	}
	if after := acquireSample(t, registry, count); after != observed+1 {
		t.Errorf("an acquire that gave up added %g observations, want 1", after-observed)
	}
}

// Each pool's waits carry the name its connection gauges carry (Stats), and each pool counts only
// its own: every pool is acquired from a different number of times, and its series counts that many.
func TestEachPoolsWaitsCarryTheNameOfItsGauges(t *testing.T) {
	t.Parallel()
	p, registry := openMeasuredStore(t)
	openEveryPool(t, p)
	pools := []*pgxpool.Pool{
		p.pool, p.rooms, p.roomAppends, p.health, p.listen, p.leases, p.outbox, p.relay.Load(), p.compaction,
		p.horizon, p.textTrees, p.githubGraphQLBulk, p.githubGraphQLTargeted,
	}
	stats := p.Stats()
	if len(pools) != len(stats) {
		t.Fatalf("this test acquires from %d pools and Stats names %d", len(pools), len(stats))
	}
	for i, pool := range pools {
		for range i + 1 {
			takeAndGiveBack(t, pool)
		}
	}
	for i, stat := range stats {
		want := float64(pools[i].Stat().AcquireCount())
		if got := acquireSample(t, registry, fmt.Sprintf(`_count{pool=%q}`, stat.Name)); got != want || want < float64(i+1) {
			t.Errorf("the pool %s gave out %g connections and its series counts %g", stat.Name, want, got)
		}
	}

	config, err := p.RegistryConfig()
	if err != nil {
		t.Fatalf("RegistryConfig: %v", err)
	}
	own, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open the registry's pool: %v", err)
	}
	t.Cleanup(own.Close)
	takeAndGiveBack(t, own)
	if got := acquireSample(t, registry, `_count{pool="registry"}`); got != 1 {
		t.Errorf("one acquire from the registry's pool added %g observations, want 1", got)
	}
	labels := strings.Count(string(registry.Text(PoolAcquireMetric)), PoolAcquireMetric+"_count{")
	if labels != len(stats)+1 {
		t.Errorf("the waits carry %d pool names, want the %d of Stats and registry", labels, len(stats))
	}
}
