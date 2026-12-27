package store

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// PoolSizes holds every pool ConnectionsPerProcess counts beyond the ones every process opens at
// the same size: the health probe's pool and retirement allowance, the registry's pool of one
// connection, the HNSW freeze's direct connection and the listener connections
// (ListenerConnections). A pool added to the sum and not here would open at production's size in a
// test process whatever its budget.
func TestPoolSizesHoldEveryPoolConnectionsPerProcessCounts(t *testing.T) {
	t.Parallel()
	if got := productionPoolSizes.total() + healthPoolSize + healthRetirementAllowance + registryPoolSize + ListenerConnections + HNSWFreezeConnections; got != ConnectionsPerProcess {
		t.Fatalf("production's PoolSizes and the unscaled pools hold %d connections, ConnectionsPerProcess %d", got, ConnectionsPerProcess)
	}
}

// A budget scales every pool between its minimum and its production size and uses the whole
// budget, the test hooks' listener counted; a budget that holds production's sizes gets exactly
// them; and one below the minimums is refused. One connection above MinBudget holds every pool at
// the minimum its own argument names (minimumPoolSizes), the four connections the lease pool needs
// for three intake take-overs at once among them, and gives the one connection left over to the
// request pool, which gives up the most of production's size. The sizes are written out, so a
// minimum lowered below its argument fails here.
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

	minPlusOne := PoolSizes{
		Request: 3, System: 2, Rooms: 1, RoomAppends: 1, Leases: 4, Outbox: 1, Relay: 1, Compaction: 1, TextTrees: 1, Horizon: 1,
		GitHubGraphQLBulk: 1, GitHubGraphQLTargeted: 1,
	}
	if sizes, err := ScaledPoolSizes(MinBudget() + 1); err != nil || sizes != minPlusOne {
		t.Errorf("budget %d, one above MinBudget: %+v, %v; want every pool at its minimum, the lease pool at 4, and the request pool at 3", MinBudget()+1, sizes, err)
	}
	if _, err := ScaledPoolSizes(MinBudget() - 1); err == nil || !strings.Contains(err.Error(), "store.MinBudget") {
		t.Errorf("budget %d, one below MinBudget: err = %v, want the refusal naming store.MinBudget", MinBudget()-1, err)
	}
}

// WithPoolBudget opens each pool PoolSizes names at the size its budget gives, the request pool
// opened beside the system pool among them, keeps the URL's nondefault idle
// time and health-check period when WithMaxConnIdleTime is omitted, and still holds the lease
// pool's callers to LeasePoolSize, the wiring a deployment runs, whatever connections the budget
// left them. The database is a migrated one of the test's own, since the request pool runs as the
// role the migrations make.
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
		t.Fatalf("open the request pool within the budget: %v", err)
	}
	rooms, err := pool.Rooms()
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
	for name, sized := range map[string]struct{ got, want int32 }{
		"request":                 {request.Config().MaxConns, want.Request},
		"system":                  {pool.Config().MaxConns, want.System},
		"rooms":                   {rooms.Config().MaxConns, want.Rooms},
		"room appends":            {appends.Config().MaxConns, want.RoomAppends},
		"leases":                  {callers.pool.pool.Config().MaxConns, want.Leases},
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
		"system":  pool.Config(),
		"request": request.Config(),
		"rooms":   rooms.Config(),
	} {
		if cfg.MaxConnIdleTime != 7*time.Minute || cfg.HealthCheckPeriod != 13*time.Second {
			t.Errorf("omitted idle option on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want the URL's 7m and 13s",
				name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
		}
	}

	reserveLeaseCallers(t, callers, LeasePoolSize)
	if err := callers.Complete(); err != nil {
		t.Errorf("%d callers of a lease pool scaled to %d: %v, want the wiring check to pass", LeasePoolSize, want.Leases, err)
	}
}

// WithMaxConnIdleTime refuses non-positive durations, keeps the URL's nondefault idle time and
// health-check period when omitted, propagates MaxConnIdleTime and HealthCheckPeriod=max(idle/5,1s)
// to the system pool, the request pool and every copied separate pool independently of or
// alongside WithPoolBudget, leaves the request pool's idle floor for hedged reads, and observably
// retires idle connections and opens fresh ones for subsequent queries. The database is a migrated
// one of the test's own, since the request pool runs as the role the migrations make.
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

	// Omitted option keeps the URL's nondefault idle time and health-check period on the system
	// and request pools and copied separate pools.
	plain, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open with default options: %v", err)
	}
	t.Cleanup(plain.Pool.Close)
	plainRequest, err := OpenRequestPool(ctx, plain.Pool)
	if err != nil {
		t.Fatalf("open the request pool without an idle option: %v", err)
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
	// across the system pool, the request pool and every copied separate pool.
	const idle15s = 15 * time.Second
	wantPeriod15s := 3 * time.Second
	withIdle, err := Open(ctx, databaseURL, WithMaxConnIdleTime(idle15s))
	if err != nil {
		t.Fatalf("open with idle %v: %v", idle15s, err)
	}
	t.Cleanup(withIdle.Pool.Close)
	if withIdle.Pool.Sizes() != productionPoolSizes || withIdle.Pool.Config().MaxConns != systemPoolSize {
		t.Errorf("WithMaxConnIdleTime alone changed pool sizes: Sizes=%+v MaxConns=%d, want %+v and %d",
			withIdle.Pool.Sizes(), withIdle.Pool.Config().MaxConns, productionPoolSizes, systemPoolSize)
	}
	request15, err := OpenRequestPool(ctx, withIdle.Pool)
	if err != nil {
		t.Fatalf("open the request pool with idle %v: %v", idle15s, err)
	}
	if got := request15.Config().MinConns; got < 2 {
		t.Errorf("the idle option changed the request pool's idle floor to %d, want at least 2 for hedged reads", got)
	}
	rooms15, err := withIdle.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	appends15, err := withIdle.Pool.RoomAppends()
	if err != nil {
		t.Fatal(err)
	}
	leases15, err := withIdle.Pool.Leases()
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
		"leases":       leases15.pool.pool.Config(),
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
	// the system pool and copied separate pools, with HealthCheckPeriod floored at 1s.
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
	if both.Pool.Sizes() != wantScaled || both.Pool.Config().MaxConns != wantScaled.System {
		t.Fatalf("budget+idle Sizes=%+v MaxConns=%d, want %+v and %d",
			both.Pool.Sizes(), both.Pool.Config().MaxConns, wantScaled, wantScaled.System)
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
		"system": both.Pool.Config(),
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
		"system": func() error { var n int; return both.Pool.QueryRow(ctx, "select 1").Scan(&n) },
		"rooms":  func() error { var n int; return rooms.QueryRow(ctx, "select 1").Scan(&n) },
		"outbox": func() error { var n int; return outbox.QueryRow(ctx, "select 1").Scan(&n) },
	} {
		if err := query(); err != nil {
			t.Fatalf("warm %s pool: %v", name, err)
		}
	}

	type retirement struct {
		systemTotal, roomsTotal, outboxTotal             int32
		systemDestroyed, roomsDestroyed, outboxDestroyed int64
	}
	testwait.Until(t, "system, rooms and outbox pools to retire their idle connections", func() (retirement, bool) {
		s, r, o := both.Pool.Stat(), rooms.Stat(), outbox.Stat()
		got := retirement{
			systemTotal:     s.TotalConns(),
			roomsTotal:      r.TotalConns(),
			outboxTotal:     o.TotalConns(),
			systemDestroyed: s.MaxIdleDestroyCount(),
			roomsDestroyed:  r.MaxIdleDestroyCount(),
			outboxDestroyed: o.MaxIdleDestroyCount(),
		}
		return got, got.systemTotal == 0 && got.roomsTotal == 0 && got.outboxTotal == 0 &&
			got.systemDestroyed >= 1 && got.roomsDestroyed >= 1 && got.outboxDestroyed >= 1
	})

	systemAfterRetire := both.Pool.Stat().NewConnsCount()
	roomsAfterRetire := rooms.Stat().NewConnsCount()
	outboxAfterRetire := outbox.Stat().NewConnsCount()
	for name, query := range map[string]func() error{
		"system": func() error { var n int; return both.Pool.QueryRow(ctx, "select 1").Scan(&n) },
		"rooms":  func() error { var n int; return rooms.QueryRow(ctx, "select 1").Scan(&n) },
		"outbox": func() error { var n int; return outbox.QueryRow(ctx, "select 1").Scan(&n) },
	} {
		if err := query(); err != nil {
			t.Fatalf("query %s pool after idle retirement: %v", name, err)
		}
	}
	if both.Pool.Stat().NewConnsCount() <= systemAfterRetire ||
		rooms.Stat().NewConnsCount() <= roomsAfterRetire ||
		outbox.Stat().NewConnsCount() <= outboxAfterRetire {
		t.Errorf("expected fresh connections after idle retirement: system %d->%d, rooms %d->%d, outbox %d->%d",
			systemAfterRetire, both.Pool.Stat().NewConnsCount(),
			roomsAfterRetire, rooms.Stat().NewConnsCount(),
			outboxAfterRetire, outbox.Stat().NewConnsCount())
	}
}
