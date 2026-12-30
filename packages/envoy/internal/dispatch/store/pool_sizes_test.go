package store

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// PoolLimits holds every pool ConnectionsPerProcess counts beyond the ones every process opens at
// the same size: the health probe's pool and retirement allowance, the registry's pool of one
// connection, the HNSW freeze's direct connection, the background index builds' pool
// (IndexBuildConnections) and the listener connections (ListenerConnections). A pool added to the
// sum and not here would open at production's size in a test process whatever its budget.
func TestPoolSizesHoldEveryPoolConnectionsPerProcessCounts(t *testing.T) {
	t.Parallel()
	if got := productionPoolSizes.total() + healthPoolSize + healthRetirementAllowance + registryPoolSize + ListenerConnections + HNSWFreezeConnections + IndexBuildConnections; got != ConnectionsPerProcess {
		t.Fatalf("production's PoolLimits and the unscaled pools hold %d connections, ConnectionsPerProcess %d", got, ConnectionsPerProcess)
	}
}

func TestScaledPoolSizesUseTheBudgetAndKeepEveryMinimum(t *testing.T) {
	t.Parallel()
	production := ConnectionsPerTestProcess
	for budget := MinBudget(); budget <= production+10; budget++ {
		sizes, err := ScaledPoolSizes(budget)
		if err != nil {
			t.Fatalf("budget %d: %v", budget, err)
		}
		scaled, floor, ceiling := sizes.fields(), minimumPoolSizes.fields(), productionPoolSizes.fields()
		for i := range scaled {
			if *scaled[i] < *floor[i] || *scaled[i] > *ceiling[i] {
				t.Fatalf("budget %d: %+v holds a pool outside its minimum %+v and its production size %+v", budget, sizes, minimumPoolSizes, productionPoolSizes)
			}
		}
		switch opened := sizes.total() + unscaledConnections; {
		case budget >= production && sizes != productionPoolSizes:
			t.Fatalf("budget %d holds production's sizes and got %+v", budget, sizes)
		case budget < production && opened != budget:
			t.Fatalf("budget %d: %+v opens %d", budget, sizes, opened)
		}
	}

	minPlusOne := PoolLimits{
		Shared: 4, Rooms: 1, DocumentChecks: 1, RoomAppends: 1, Leases: 5, Outbox: 1, Relay: 1, Compaction: 1, TextTrees: 1, Horizon: 1,
		GitHubGraphQLBulk: 1, GitHubGraphQLTargeted: 1,
	}
	if sizes, err := ScaledPoolSizes(MinBudget() + 1); err != nil || sizes != minPlusOne {
		t.Errorf("budget %d, one above MinBudget: %+v, %v; want the lease pool at 5 and every other pool at its minimum", MinBudget()+1, sizes, err)
	}
	if _, err := ScaledPoolSizes(MinBudget() - 1); err == nil || !strings.Contains(err.Error(), "store.MinBudget") {
		t.Errorf("budget %d, one below MinBudget: err = %v, want the refusal naming store.MinBudget", MinBudget()-1, err)
	}
}

// WithPoolBudget opens each pool PoolLimits names at the size its budget gives, keeps the URL's
// nondefault idle time and health-check period when WithMaxConnIdleTime is omitted, and still
// finds the lease pool's LeasePoolSize declared callers complete, the wiring a deployment runs,
// whatever connections the budget left them.
func TestOpenWithPoolBudgetSizesEveryPoolToItsBudget(t *testing.T) {
	t.Parallel()
	budget := MinBudget()
	want, err := ScaledPoolSizes(budget)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []int{0, -1, MinBudget() - 1} {
		if _, err := Open(context.Background(), "postgres://user@127.0.0.1:1/never-opened", WithPoolBudget(bad)); err == nil || !strings.Contains(err.Error(), "store.MinBudget") {
			t.Errorf("Open with WithPoolBudget(%d): %v, want the refusal naming store.MinBudget", bad, err)
		}
	}
	source := openTestStore(t)
	testURL := source.Pool.Config().ConnConfig.ConnString()
	parsed, err := url.Parse(testURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database URL does not parse")
	}
	// DatabaseURL replaces the path and any dbname or database pair with the database it is given,
	// so it is given the one pgx connects to, which such a pair names over the path.
	connConfig, err := pgx.ParseConfig(testURL)
	if err != nil {
		// pgx's error can wrap one that quotes the URL's password, so none of it is printed.
		t.Fatal("pgx does not parse the test database URL")
	}
	databaseURL := testdb.DatabaseURL(*parsed, connConfig.Database, "pool_max_conn_idle_time=7m", "pool_health_check_period=13s")
	database, err := Open(context.Background(), databaseURL, WithPoolBudget(budget))
	if err != nil {
		t.Fatalf("open with budget %d: %v", budget, err)
	}
	t.Cleanup(database.Pool.Close)
	pool := database.Pool
	if pool.Sizes() != want {
		t.Errorf("Sizes = %+v, want %+v", pool.Sizes(), want)
	}

	request, err := OpenRequestPool(context.Background(), pool)
	if err != nil {
		t.Fatalf("open request pool within budget: %v", err)
	}
	rooms, err := pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	checks, err := pool.DocumentChecks()
	if err != nil {
		t.Fatal(err)
	}
	appends, err := pool.RoomAppends()
	if err != nil {
		t.Fatal(err)
	}
	callers, err := pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.pool.Pool()
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.OpenRelay(); err != nil {
		t.Fatal(err)
	}
	relay := pool.relay.Load()
	compaction, err := pool.Compaction()
	if err != nil {
		t.Fatal(err)
	}
	textTrees, err := pool.TextTrees()
	if err != nil {
		t.Fatal(err)
	}
	horizon, err := pool.Horizon()
	if err != nil {
		t.Fatal(err)
	}
	bulk, err := pool.githubGraphQLPool(true)
	if err != nil {
		t.Fatal(err)
	}
	targeted, err := pool.githubGraphQLPool(false)
	if err != nil {
		t.Fatal(err)
	}
	if bulk == targeted {
		t.Fatal("bulk and targeted GraphQL reads share one connection pool")
	}
	wantRequest, wantSystem := divideShared(roles.All, int(want.Shared))
	for name, sized := range map[string]struct{ got, want int32 }{
		"request":                 {request.Config().MaxConns, int32(wantRequest)},
		"system":                  {pool.Config().MaxConns, int32(wantSystem)},
		"rooms":                   {rooms.Config().MaxConns, want.Rooms},
		"document checks":         {checks.Config().MaxConns, want.DocumentChecks},
		"room appends":            {appends.Config().MaxConns, want.RoomAppends},
		"leases":                  {leases.Config().MaxConns, want.Leases},
		"outbox":                  {outbox.Config().MaxConns, want.Outbox},
		"relay":                   {relay.Config().MaxConns, want.Relay},
		"compaction":              {compaction.Config().MaxConns, want.Compaction},
		"text trees":              {textTrees.Config().MaxConns, want.TextTrees},
		"horizon":                 {horizon.Config().MaxConns, want.Horizon},
		"GitHub bulk GraphQL":     {bulk.Config().MaxConns, want.GitHubGraphQLBulk},
		"GitHub targeted GraphQL": {targeted.Config().MaxConns, want.GitHubGraphQLTargeted},
	} {
		if sized.got != sized.want {
			t.Errorf("the %s pool holds at most %d connections, want %d", name, sized.got, sized.want)
		}
	}

	for name, cfg := range map[string]*pgxpool.Config{
		"request": request.Config(),
		"system":  pool.Config(),
		"rooms":   rooms.Config(),
	} {
		if cfg.MaxConnIdleTime != 7*time.Minute || cfg.HealthCheckPeriod != 13*time.Second {
			t.Errorf("omitted idle option on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want the URL's 7m and 13s",
				name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
		}
	}

	declared := reserveLeaseCallers(t, callers, LeasePoolSize)
	if err := callers.Complete(declared); err != nil {
		t.Errorf("%d callers of a lease pool scaled to %d: %v, want the wiring check to pass", LeasePoolSize, want.Leases, err)
	}
}

func TestOpenWithMaxConnIdleTimeRetiresIdleConnectionsAcrossCopiedPools(t *testing.T) {
	t.Parallel()
	for _, invalid := range []time.Duration{0, -time.Second} {
		if _, err := Open(context.Background(), "postgres://user@127.0.0.1:1/never-opened", WithMaxConnIdleTime(invalid)); err == nil || err.Error() != "max connection idle time "+invalid.String()+" (expected a positive Go duration)" {
			t.Errorf("Open with WithMaxConnIdleTime(%v): %v, want the positive-duration option refusal", invalid, err)
		}
	}

	source := openTestStore(t)
	testURL := source.Pool.Config().ConnConfig.ConnString()
	parsed, err := url.Parse(testURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database URL does not parse")
	}
	// DatabaseURL replaces the path and any dbname or database pair with the database it is given,
	// so it is given the one pgx connects to, which such a pair names over the path.
	connConfig, err := pgx.ParseConfig(testURL)
	if err != nil {
		// pgx's error can wrap one that quotes the URL's password, so none of it is printed.
		t.Fatal("pgx does not parse the test database URL")
	}
	databaseURL := testdb.DatabaseURL(*parsed, connConfig.Database, "pool_max_conn_idle_time=7m", "pool_health_check_period=13s")
	ctx := testwait.Context(t)

	// Omitted option keeps the URL's nondefault idle time and health-check period on the shared
	// pool and copied separate pools.
	plain, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open with default options: %v", err)
	}
	t.Cleanup(plain.Pool.Close)
	plainRequest, err := OpenRequestPool(ctx, plain.Pool)
	if err != nil {
		t.Fatal(err)
	}
	plainRooms, err := plain.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]*pgxpool.Config{
		"system":  plain.Pool.Config(),
		"request": plainRequest.Config(),
		"rooms":   plainRooms.Config(),
	} {
		if cfg.MaxConnIdleTime != 7*time.Minute || cfg.HealthCheckPeriod != 13*time.Second {
			t.Errorf("default Open on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want the URL's 7m and 13s",
				name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
		}
	}

	// Configured idle time alone preserves production pool sizes and sets HealthCheckPeriod=idle/5
	// across the shared pool and every copied separate pool.
	const idle15s = 15 * time.Second
	wantPeriod15s := 3 * time.Second
	withIdle, err := Open(ctx, databaseURL, WithMaxConnIdleTime(idle15s))
	if err != nil {
		t.Fatalf("open with idle %v: %v", idle15s, err)
	}
	t.Cleanup(withIdle.Pool.Close)
	_, idleSystem := SharedPartsFor(roles.All, PoolSizes{})
	if withIdle.Pool.Sizes() != productionPoolSizes || int(withIdle.Pool.Config().MaxConns) != idleSystem {
		t.Errorf("WithMaxConnIdleTime alone changed pool sizes: Sizes=%+v MaxConns=%d, want %+v and %d",
			withIdle.Pool.Sizes(), withIdle.Pool.Config().MaxConns, productionPoolSizes, idleSystem)
	}
	request15, err := OpenRequestPool(ctx, withIdle.Pool)
	if err != nil {
		t.Fatal(err)
	}
	rooms15, err := withIdle.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	appends15, err := withIdle.Pool.RoomAppends()
	if err != nil {
		t.Fatal(err)
	}
	leaseCallers15, err := withIdle.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases15, err := leaseCallers15.pool.Pool()
	if err != nil {
		t.Fatal(err)
	}
	outbox15, err := withIdle.Pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	compaction15, err := withIdle.Pool.Compaction()
	if err != nil {
		t.Fatal(err)
	}
	textTrees15, err := withIdle.Pool.TextTrees()
	if err != nil {
		t.Fatal(err)
	}
	horizon15, err := withIdle.Pool.Horizon()
	if err != nil {
		t.Fatal(err)
	}
	health15, err := withIdle.Pool.healthPool()
	if err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]*pgxpool.Config{
		"system":       withIdle.Pool.Config(),
		"request":      request15.Config(),
		"rooms":        rooms15.Config(),
		"room appends": appends15.Config(),
		"leases":       leases15.Config(),
		"outbox":       outbox15.Config(),
		"compaction":   compaction15.Config(),
		"text trees":   textTrees15.Config(),
		"horizon":      horizon15.Config(),
		"health":       health15.Config(),
	} {
		if cfg.MaxConnIdleTime != idle15s || cfg.HealthCheckPeriod != wantPeriod15s {
			t.Errorf("%s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want %v and %v",
				name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod, idle15s, wantPeriod15s)
		}
	}

	// Coexistence with WithPoolBudget and observable idle retirement plus subsequent reuse across
	// the shared pool and copied separate pools, with HealthCheckPeriod floored at 1s.
	budget := MinBudget()
	const shortIdle = 100 * time.Millisecond
	wantScaled, err := ScaledPoolSizes(budget)
	if err != nil {
		t.Fatal(err)
	}
	// This store must retire to zero even when the input DSN asks to retain idle connections.
	retirementURL := testdb.DatabaseURL(*parsed, connConfig.Database,
		"pool_max_conn_idle_time=7m", "pool_health_check_period=13s", "pool_min_conns=0", "pool_min_idle_conns=0")
	both, err := Open(ctx, retirementURL, WithPoolBudget(budget), WithMaxConnIdleTime(shortIdle))
	if err != nil {
		t.Fatalf("open with budget %d and idle %v: %v", budget, shortIdle, err)
	}
	t.Cleanup(both.Pool.Close)
	_, wantSystem := divideShared(roles.All, int(wantScaled.Shared))
	if both.Pool.Sizes() != wantScaled || int(both.Pool.Config().MaxConns) != wantSystem {
		t.Fatalf("budget+idle Sizes=%+v MaxConns=%d, want %+v and %d",
			both.Pool.Sizes(), both.Pool.Config().MaxConns, wantScaled, wantSystem)
	}
	rooms, err := both.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := both.Pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]*pgxpool.Config{
		"shared": both.Pool.Config(),
		"rooms":  rooms.Config(),
		"outbox": outbox.Config(),
	} {
		if cfg.MaxConnIdleTime != shortIdle || cfg.HealthCheckPeriod != time.Second {
			t.Fatalf("budget+idle %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want %v and 1s",
				name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod, shortIdle)
		}
	}
	if rooms.Config().MaxConns != wantScaled.Rooms || outbox.Config().MaxConns != wantScaled.Outbox {
		t.Fatalf("budget+idle separate MaxConns: rooms=%d outbox=%d, want %d and %d",
			rooms.Config().MaxConns, outbox.Config().MaxConns, wantScaled.Rooms, wantScaled.Outbox)
	}

	for name, query := range map[string]func() error{
		"shared": func() error { var n int; return both.Pool.QueryRow(ctx, "select 1").Scan(&n) },
		"rooms":  func() error { var n int; return rooms.QueryRow(ctx, "select 1").Scan(&n) },
		"outbox": func() error { var n int; return outbox.QueryRow(ctx, "select 1").Scan(&n) },
	} {
		if err := query(); err != nil {
			t.Fatalf("warm %s pool: %v", name, err)
		}
	}

	type retirement struct {
		sharedTotal, roomsTotal, outboxTotal             int32
		sharedDestroyed, roomsDestroyed, outboxDestroyed int64
	}
	testwait.Until(t, "shared, rooms and outbox pools to retire their idle connections", func() (retirement, bool) {
		s, r, o := both.Pool.Stat(), rooms.Stat(), outbox.Stat()
		got := retirement{
			sharedTotal:     s.TotalConns(),
			roomsTotal:      r.TotalConns(),
			outboxTotal:     o.TotalConns(),
			sharedDestroyed: s.MaxIdleDestroyCount(),
			roomsDestroyed:  r.MaxIdleDestroyCount(),
			outboxDestroyed: o.MaxIdleDestroyCount(),
		}
		return got, got.sharedTotal == 0 && got.roomsTotal == 0 && got.outboxTotal == 0 &&
			got.sharedDestroyed >= 1 && got.roomsDestroyed >= 1 && got.outboxDestroyed >= 1
	})

	sharedAfterRetire := both.Pool.Stat().NewConnsCount()
	roomsAfterRetire := rooms.Stat().NewConnsCount()
	outboxAfterRetire := outbox.Stat().NewConnsCount()
	for name, query := range map[string]func() error{
		"shared": func() error { var n int; return both.Pool.QueryRow(ctx, "select 1").Scan(&n) },
		"rooms":  func() error { var n int; return rooms.QueryRow(ctx, "select 1").Scan(&n) },
		"outbox": func() error { var n int; return outbox.QueryRow(ctx, "select 1").Scan(&n) },
	} {
		if err := query(); err != nil {
			t.Fatalf("query %s pool after idle retirement: %v", name, err)
		}
	}
	if both.Pool.Stat().NewConnsCount() <= sharedAfterRetire ||
		rooms.Stat().NewConnsCount() <= roomsAfterRetire ||
		outbox.Stat().NewConnsCount() <= outboxAfterRetire {
		t.Errorf("expected fresh connections after idle retirement: shared %d->%d, rooms %d->%d, outbox %d->%d",
			sharedAfterRetire, both.Pool.Stat().NewConnsCount(),
			roomsAfterRetire, rooms.Stat().NewConnsCount(),
			outboxAfterRetire, outbox.Stat().NewConnsCount())
	}
}
