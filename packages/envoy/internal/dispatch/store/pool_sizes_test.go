package store

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A subset of the pools a serving process's budget scales (cmd/dispatch's budgetedPools), in its
// order: all but the two GitHub GraphQL lanes, which package ratelimit declares. And the
// connections a process opens outside them whatever its budget: the health probe's and the
// registry's pools, the HNSW freeze's direct connection, the five production listeners and the test
// hooks' listener.
var (
	testBudgetedPools = []Purpose{
		SharedPurpose, testRoomsPurpose, testRoomAppendsPurpose, testLeasePurpose, testOutboxPurpose,
		testRelayPurpose, testCompactionPurpose, testTextTreesPurpose, testHorizonPurpose,
	}
	testBudgetFixed = 1 + 1 + 1 + 5 + 1
)

// testBudgetSizes is the size b gives each of testBudgetedPools, in their order.
func testBudgetSizes(b Budget) []int32 {
	sizes := make([]int32, len(testBudgetedPools))
	for i, pool := range testBudgetedPools {
		sizes[i] = b.Of(pool).Size
	}
	return sizes
}

// A budget scales every pool between its minimum and its production size and uses the whole
// budget, the fixed connections counted; a budget that holds production's sizes gets exactly
// them; and one below the minimums is refused. One connection above MinBudget holds every pool at
// the minimum its own Purpose names, the four connections the lease pool needs for three intake
// take-overs at once among them, and gives the one connection left over to the shared pool, which
// gives up the most of production's size. The sizes are written out, so a minimum lowered below
// its argument fails here. The zero Budget is no budget: every pool at its Size.
func TestNewBudgetUsesTheBudgetAndKeepsEveryMinimum(t *testing.T) {
	t.Parallel()
	least := MinBudget(testBudgetFixed, testBudgetedPools...)
	production := testBudgetFixed
	for _, pool := range testBudgetedPools {
		production += int(pool.Size)
	}
	for budget := least; budget <= production+10; budget++ {
		scaled, err := NewBudget(budget, testBudgetFixed, testBudgetedPools...)
		if err != nil {
			t.Fatalf("budget %d: %v", budget, err)
		}
		opened := testBudgetFixed
		for i, size := range testBudgetSizes(scaled) {
			pool := testBudgetedPools[i]
			if size < pool.MinSize || size > pool.Size {
				t.Fatalf("budget %d: the %s pool holds %d, outside its minimum %d and its production size %d", budget, pool.Name, size, pool.MinSize, pool.Size)
			}
			opened += int(size)
		}
		switch {
		case budget >= production && opened != production:
			t.Fatalf("budget %d holds production's sizes and opens %d (%v)", budget, opened, testBudgetSizes(scaled))
		case budget < production && opened != budget:
			t.Fatalf("budget %d: %v opens %d", budget, testBudgetSizes(scaled), opened)
		}
	}

	scaled, err := NewBudget(least+1, testBudgetFixed, testBudgetedPools...)
	if want := []int32{3, 1, 1, 4, 1, 1, 1, 1, 1}; err != nil || !slices.Equal(testBudgetSizes(scaled), want) {
		t.Errorf("budget %d, one above MinBudget: %v, %v; want every pool at its minimum, the lease pool at 4, and the shared pool at 3 (%v)", least+1, testBudgetSizes(scaled), err, want)
	}
	if _, err := NewBudget(least-1, testBudgetFixed, testBudgetedPools...); err == nil || !strings.Contains(err.Error(), "store.MinBudget") {
		t.Errorf("budget %d, one below MinBudget: err = %v, want the refusal naming store.MinBudget", least-1, err)
	}
	for _, pool := range testBudgetedPools {
		if got := (Budget{}).Of(pool).Size; got != pool.Size {
			t.Errorf("the zero Budget opens the %s pool at %d, want its Size %d", pool.Name, got, pool.Size)
		}
	}
}

// WithBudget opens the shared pool at the size its budget gives it, and a purpose pool declared at
// the size the same budget gives it (Budget.Of) opens there; the URL's nondefault idle time and
// health-check period stay when WithMaxConnIdleTime is omitted, and the lease pool's callers are
// still held to duty.LeasePoolSize, the wiring a deployment runs, whatever connections the budget
// left them.
func TestOpenWithBudgetSizesEveryPoolToItsBudget(t *testing.T) {
	t.Parallel()
	budget := MinBudget(testBudgetFixed, testBudgetedPools...)
	scaled, err := NewBudget(budget, testBudgetFixed, testBudgetedPools...)
	if err != nil {
		t.Fatal(err)
	}
	testURL := testDatabaseURL(t)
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
	database, err := Open(context.Background(), databaseURL, WithBudget(scaled))
	if err != nil {
		t.Fatalf("open with budget %d: %v", budget, err)
	}
	t.Cleanup(database.Pool.Close)
	pool := database.Pool
	if got, want := pool.Config().MaxConns, scaled.Of(SharedPurpose).Size; got != want {
		t.Errorf("the shared pool holds at most %d connections, want %d", got, want)
	}
	open := func(spec Purpose) *pgxpool.Pool {
		t.Helper()
		declared := NewPurposePool(pool, scaled.Of(spec))
		t.Cleanup(declared.Close)
		opened, err := declared.Open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", spec.Name, err)
		}
		return opened
	}
	var rooms *pgxpool.Pool
	for _, spec := range testBudgetedPools[1:] {
		opened := open(spec)
		if got, want := opened.Config().MaxConns, scaled.Of(spec).Size; got != want {
			t.Errorf("the %s pool holds at most %d connections, want %d", spec.Name, got, want)
		}
		if spec.Name == testRoomsPurpose.Name {
			rooms = opened
		}
	}

	for name, cfg := range map[string]*pgxpool.Config{
		"shared": pool.Config(),
		"rooms":  rooms.Config(),
	} {
		if cfg.MaxConnIdleTime != 7*time.Minute || cfg.HealthCheckPeriod != 13*time.Second {
			t.Errorf("omitted idle option on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want the URL's 7m and 13s",
				name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
		}
	}

	leases := NewPurposePool(pool, scaled.Of(testLeasePurpose))
	callers, err := NewLeaseCallers(leases, duty.LeasePoolSize)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(callers.Close)
	reserveLeaseCallers(t, callers, duty.LeasePoolSize)
	if err := callers.Complete(); err != nil {
		t.Errorf("%d callers of a lease pool scaled to %d: %v, want the wiring check to pass", duty.LeasePoolSize, scaled.Of(testLeasePurpose).Size, err)
	}
}

// WithMaxConnIdleTime refuses non-positive durations, keeps the URL's nondefault idle time and
// health-check period when omitted, propagates MaxConnIdleTime and HealthCheckPeriod=max(idle/5,1s)
// to the shared pool and every purpose pool copied from it independently of or alongside
// WithBudget, and observably retires idle connections and opens fresh ones for subsequent queries.
func TestOpenWithMaxConnIdleTimeRetiresIdleConnectionsAcrossCopiedPools(t *testing.T) {
	t.Parallel()
	for _, invalid := range []time.Duration{0, -time.Second} {
		if _, err := Open(context.Background(), "postgres://user@127.0.0.1:1/never-opened", WithMaxConnIdleTime(invalid)); err == nil || err.Error() != "max connection idle time "+invalid.String()+" (expected a positive Go duration)" {
			t.Errorf("Open with WithMaxConnIdleTime(%v): %v, want the positive-duration option refusal", invalid, err)
		}
	}

	testURL := testDatabaseURL(t)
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
	purpose := func(shared *Pool, spec Purpose) *pgxpool.Pool {
		t.Helper()
		declared := NewPurposePool(shared, spec)
		t.Cleanup(declared.Close)
		opened, err := declared.Open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", spec.Name, err)
		}
		return opened
	}

	// Omitted option keeps the URL's nondefault idle time and health-check period on the shared
	// pool and copied purpose pools.
	plain, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open with default options: %v", err)
	}
	t.Cleanup(plain.Pool.Close)
	plainRooms := purpose(plain.Pool, testRoomsPurpose)
	for name, cfg := range map[string]*pgxpool.Config{
		"shared": plain.Pool.Config(),
		"rooms":  plainRooms.Config(),
	} {
		if cfg.MaxConnIdleTime != 7*time.Minute || cfg.HealthCheckPeriod != 13*time.Second {
			t.Errorf("default Open on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want the URL's 7m and 13s",
				name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
		}
	}

	// Configured idle time alone keeps the shared pool at SharedPoolSize and sets
	// HealthCheckPeriod=idle/5 across the shared pool and every copied purpose pool.
	const idle15s = 15 * time.Second
	wantPeriod15s := 3 * time.Second
	withIdle, err := Open(ctx, databaseURL, WithMaxConnIdleTime(idle15s))
	if err != nil {
		t.Fatalf("open with idle %v: %v", idle15s, err)
	}
	t.Cleanup(withIdle.Pool.Close)
	if got := withIdle.Pool.Config().MaxConns; got != SharedPoolSize {
		t.Errorf("WithMaxConnIdleTime alone opened the shared pool at %d connections, want %d", got, SharedPoolSize)
	}
	configs := map[string]*pgxpool.Config{"shared": withIdle.Pool.Config()}
	for _, spec := range append(testBudgetedPools[1:], testHealthPurpose) {
		configs[spec.Name] = purpose(withIdle.Pool, spec).Config()
	}
	for name, cfg := range configs {
		if cfg.MaxConnIdleTime != idle15s || cfg.HealthCheckPeriod != wantPeriod15s {
			t.Errorf("%s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want %v and %v",
				name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod, idle15s, wantPeriod15s)
		}
	}

	// Coexistence with WithBudget and observable idle retirement plus subsequent reuse across
	// the shared pool and copied purpose pools, with HealthCheckPeriod floored at 1s.
	budget := MinBudget(testBudgetFixed, testBudgetedPools...)
	const shortIdle = 100 * time.Millisecond
	scaled, err := NewBudget(budget, testBudgetFixed, testBudgetedPools...)
	if err != nil {
		t.Fatal(err)
	}
	// This store must retire to zero even when the input DSN asks to retain idle connections.
	retirementURL := testdb.DatabaseURL(*parsed, connConfig.Database,
		"pool_max_conn_idle_time=7m", "pool_health_check_period=13s", "pool_min_conns=0", "pool_min_idle_conns=0")
	both, err := Open(ctx, retirementURL, WithBudget(scaled), WithMaxConnIdleTime(shortIdle))
	if err != nil {
		t.Fatalf("open with budget %d and idle %v: %v", budget, shortIdle, err)
	}
	t.Cleanup(both.Pool.Close)
	if got, want := both.Pool.Config().MaxConns, scaled.Of(SharedPurpose).Size; got != want {
		t.Fatalf("budget+idle shared pool holds at most %d connections, want %d", got, want)
	}
	rooms := purpose(both.Pool, scaled.Of(testRoomsPurpose))
	outbox := purpose(both.Pool, scaled.Of(testOutboxPurpose))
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
	if rooms.Config().MaxConns != scaled.Of(testRoomsPurpose).Size || outbox.Config().MaxConns != scaled.Of(testOutboxPurpose).Size {
		t.Fatalf("budget+idle purpose pool MaxConns: rooms=%d outbox=%d, want %d and %d",
			rooms.Config().MaxConns, outbox.Config().MaxConns, scaled.Of(testRoomsPurpose).Size, scaled.Of(testOutboxPurpose).Size)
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
