package store

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/metrics"
)

func poolConnectionsOf(t *testing.T, registry *metrics.Registry) map[string]map[string]int64 {
	t.Helper()
	read := map[string]map[string]int64{}
	for line := range strings.SplitSeq(string(registry.Text(PoolConnectionsMetric)), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cut := strings.LastIndexByte(line, ' ')
		labels, found := strings.CutPrefix(line[:cut], PoolConnectionsMetric+`{pool="`)
		pool, state, named := strings.Cut(strings.TrimSuffix(labels, `"}`), `",state="`)
		if !found || !named {
			t.Fatalf("a line of %s names no pool and state: %q", PoolConnectionsMetric, line)
		}
		value, err := strconv.ParseInt(line[cut+1:], 10, 64)
		if err != nil {
			t.Fatalf("the value of %q: %v", line, err)
		}
		if read[pool] == nil {
			read[pool] = map[string]int64{}
		}
		read[pool][state] = value
	}
	return read
}

// Every pool this package opens has its connections counted under its own name, from the moment
// it opens and not before, with its size as max: the shared pool from the start, each separate
// pool once it is asked for, and a pool another package opened from Config (the server process
// registry's, processes.Register) while it is tracked. The list of pools is read from pool.go and
// store.go themselves (poolConstructorNames), so a pool added there without a row here fails by
// name. Connections held on the shared pool and the rooms pool read as acquired on each, and as
// idle once given back. The store is a database of its own opened through Open, as
// TestEveryPoolHasItsOwnPoolLabel's is.
func TestPoolConnectionGaugesFollowEachPool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	pool := database.Pool
	registry := metrics.New()
	pool.ObserveConnections(registry)
	if read := poolConnectionsOf(t, registry); !slices.Equal(slices.Sorted(maps.Keys(read)), []string{SharedPoolName}) {
		t.Fatalf("before any separate pool opened the gauge reads pools %q, want the shared pool alone", slices.Sorted(maps.Keys(read)))
	}

	sizes := pool.Sizes()
	opened := func(t *testing.T, opened *pgxpool.Pool, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("open the pool: %v", err)
		}
		if opened == nil {
			t.Fatal("the pool opened no pool")
		}
	}
	pools := map[string]struct {
		size int32
		open func(t *testing.T)
	}{
		SharedPoolName:          {sizes.Shared, func(*testing.T) {}},
		"document rooms":        {sizes.Rooms, func(t *testing.T) { p, err := pool.Rooms(); opened(t, p, err) }},
		"document room appends": {sizes.RoomAppends, func(t *testing.T) { p, err := pool.RoomAppends(); opened(t, p, err) }},
		"health probe":          {healthPoolSize, func(t *testing.T) { p, err := pool.healthPool(); opened(t, p, err) }},
		"document compaction":   {sizes.Compaction, func(t *testing.T) { p, err := pool.Compaction(); opened(t, p, err) }},
		"event horizon":         {sizes.Horizon, func(t *testing.T) { p, err := pool.Horizon(); opened(t, p, err) }},
		"listener": {listenerPoolSize, func(t *testing.T) {
			conn, err := pool.Listener(ctx)
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			_ = conn.Close(ctx)
		}},
		"loop leases": {sizes.Leases, func(t *testing.T) {
			if _, err := pool.Leases(); err != nil {
				t.Fatalf("open the lease pool: %v", err)
			}
		}},
		"events outbox": {sizes.Outbox, func(t *testing.T) {
			if _, err := pool.Outbox(); err != nil {
				t.Fatalf("open the outbox pool: %v", err)
			}
		}},
		"display tree fill": {sizes.TextTrees, func(t *testing.T) {
			if _, err := pool.TextTrees(); err != nil {
				t.Fatalf("open the display tree fill's pool: %v", err)
			}
		}},
		"delivery relay": {sizes.Relay, func(t *testing.T) {
			if err := pool.OpenRelay(); err != nil {
				t.Fatalf("open the relay pool: %v", err)
			}
		}},
		"GitHub bulk GraphQL": {sizes.GitHubGraphQLBulk, func(t *testing.T) {
			p, err := pool.githubGraphQLPool(true)
			opened(t, p, err)
		}},
		"GitHub targeted GraphQL": {sizes.GitHubGraphQLTargeted, func(t *testing.T) {
			p, err := pool.githubGraphQLPool(false)
			opened(t, p, err)
		}},
	}
	if constructed, listed := poolConstructorNames(t), slices.Sorted(maps.Keys(pools)); !slices.Equal(constructed, listed) {
		t.Fatalf("pool.go and store.go open pools %q, and this test opens %q: each pool needs its row here", constructed, listed)
	}

	for _, name := range slices.Sorted(maps.Keys(pools)) {
		if _, counted := poolConnectionsOf(t, registry)[name]; counted && name != SharedPoolName {
			t.Errorf("the %s pool has a series before it opened", name)
		}
		pools[name].open(t)
		read := poolConnectionsOf(t, registry)[name]
		if read == nil {
			t.Errorf("the %s pool has no series once it opened", name)
			continue
		}
		if read["max"] != int64(pools[name].size) {
			t.Errorf("the %s pool's max reads %d, want its size %d", name, read["max"], pools[name].size)
		}
		for _, state := range []string{"acquired", "idle", "constructing"} {
			if _, ok := read[state]; !ok {
				t.Errorf("the %s pool has no %s series", name, state)
			}
		}
	}

	t.Run("held connections read as acquired on their own pool", func(t *testing.T) {
		first, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire on the shared pool: %v", err)
		}
		second, err := pool.Acquire(ctx)
		if err != nil {
			first.Release()
			t.Fatalf("acquire a second connection of the shared pool: %v", err)
		}
		rooms, err := pool.Rooms()
		if err != nil {
			t.Fatalf("open the rooms pool: %v", err)
		}
		room, err := rooms.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire on the rooms pool: %v", err)
		}
		read := poolConnectionsOf(t, registry)
		if read[SharedPoolName]["acquired"] != 2 || read["document rooms"]["acquired"] != 1 || read["document room appends"]["acquired"] != 0 {
			t.Errorf("with two shared connections and one rooms connection held the gauge reads acquired %d on the shared pool, %d on the rooms pool and %d on the room-appends pool, want 2, 1 and 0",
				read[SharedPoolName]["acquired"], read["document rooms"]["acquired"], read["document room appends"]["acquired"])
		}
		first.Release()
		second.Release()
		room.Release()
		read = poolConnectionsOf(t, registry)
		if read[SharedPoolName]["acquired"] != 0 || read[SharedPoolName]["idle"] < 2 || read["document rooms"]["acquired"] != 0 || read["document rooms"]["idle"] < 1 {
			t.Errorf("once given back the gauge reads %v on the shared pool and %v on the rooms pool, want nothing acquired and the connections idle", read[SharedPoolName], read["document rooms"])
		}
	})

	t.Run("a pool another package opened counts while it is tracked", func(t *testing.T) {
		config := pool.Config()
		config.MaxConns = RegistryPoolSize()
		own, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatalf("open a pool from Config: %v", err)
		}
		defer own.Close()
		if _, counted := poolConnectionsOf(t, registry)[RegistryPoolName]; counted {
			t.Fatalf("the %s pool has a series before it is tracked", RegistryPoolName)
		}
		untrack := pool.Track(RegistryPoolName, own)
		read := poolConnectionsOf(t, registry)[RegistryPoolName]
		if read == nil || read["max"] != int64(RegistryPoolSize()) {
			t.Fatalf("the tracked %s pool reads %v, want a series with max %d", RegistryPoolName, read, RegistryPoolSize())
		}
		untrack()
		if _, counted := poolConnectionsOf(t, registry)[RegistryPoolName]; counted {
			t.Fatalf("the %s pool still has a series once untracked", RegistryPoolName)
		}
	})
}
