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

func TestAWaitForAPooledConnectionIsObservedAtItsLength(t *testing.T) {
	t.Parallel()
	pool, registry := openMeasuredStore(t)
	health, err := pool.healthPool()
	if err != nil {
		t.Fatalf("open the health pool: %v", err)
	}
	takeAndGiveBack(t, health)
	count, sum := `_count{pool="health"}`, `_sum{pool="health"}`

	dialed := acquireSample(t, registry, sum)
	var measured time.Duration
	for range 50 {
		began := time.Now()
		conn, err := health.Acquire(context.Background())
		measured += time.Since(began)
		if err != nil {
			t.Fatalf("acquire the free connection: %v", err)
		}
		conn.Release()
	}
	if got := acquireSample(t, registry, count); got != 51 {
		t.Fatalf("51 acquires of a free connection added %g observations", got)
	}
	if observed := acquireSample(t, registry, sum) - dialed; observed <= 0 || observed > measured.Seconds() {
		t.Errorf("50 acquires of a free connection that took %g s in all were observed at %g s in all, want more than none and no more than they took", measured.Seconds(), observed)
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

//nolint:paralleltest // captureLogs replaces the default logger.
func TestASearchableWriteOnEachPoolLogsItsCommit(t *testing.T) {
	logged := captureLogs(t)
	p, _ := openMeasuredStore(t)
	openEveryPool(t, p)
	for i, pool := range everyPool(p) {
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(`do $$ begin raise notice using message = '%s', detail = 'comment on-pool-%d'; end $$`,
			queuedSearchItemNotice, i)); err != nil {
			t.Fatalf("queue an item on the pool %s: %v", p.Stats()[i].Name, err)
		}
		if written := logged.String(); strings.Count(written, SearchWriteCommittedLine) != i+1 || !strings.Contains(written, fmt.Sprintf("on-pool-%d", i)) {
			t.Errorf("after a searchable write on each pool up to %s the log holds %q", p.Stats()[i].Name, written)
		}
	}
}

func everyPool(p *Pool) []*pgxpool.Pool {
	return []*pgxpool.Pool{
		p.pool, p.rooms, p.documentChecks, p.roomAppends, p.health, p.listen, p.leases, p.outbox, p.relay.Load(), p.compaction,
		p.horizon, p.eventWakes, p.textTrees, p.indexBuilds, p.githubGraphQLBulk, p.githubGraphQLTargeted,
	}
}

func TestEachPoolsWaitsCarryTheNameOfItsGauges(t *testing.T) {
	t.Parallel()
	p, registry := openMeasuredStore(t)
	waits := func(name string) float64 { return acquireSample(t, registry, fmt.Sprintf(`_count{pool=%q}`, name)) }
	takeAndGiveBack(t, p.pool)
	if alone := p.Stats()[0]; alone.Name != "requests" || waits(alone.Name) != float64(p.pool.Stat().AcquireCount()) {
		t.Fatalf("with no request pool open the shared pool is %s in Stats, gave out %d connections and its series counts %g, want requests and two equal counts",
			alone.Name, p.pool.Stat().AcquireCount(), waits(alone.Name))
	}
	request, err := openRequestPool(t.Context(), p, asOwner, 1)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	openEveryPool(t, p)
	pools := append([]*pgxpool.Pool{request.pool}, everyPool(p)...)
	stats := p.Stats()
	if len(pools) != len(stats) {
		t.Fatalf("this test acquires from %d pools and Stats names %d", len(pools), len(stats))
	}
	if stats[0].Name != "requests" || stats[1].Name != "system" {
		t.Fatalf("Stats names the request pool %s and the shared pool beside it %s, want requests and system", stats[0].Name, stats[1].Name)
	}
	for i, pool := range pools {
		gaveOut, seen := pool.Stat().AcquireCount(), waits(stats[i].Name)
		for range i + 1 {
			takeAndGiveBack(t, pool)
		}
		want := float64(pool.Stat().AcquireCount() - gaveOut)
		if got := waits(stats[i].Name) - seen; got != want || want < float64(i+1) {
			t.Errorf("the pool %s gave out %g connections and its series counts %g", stats[i].Name, want, got)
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
