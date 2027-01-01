//go:build testhooks

package store

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// PoolLimits holds every pool ConnectionsPerProcess counts beyond the ones every process opens at
// the same size: the health probe's pool and retirement allowance, the registry's and the event
// wakes' pools of one connection, the HNSW freeze's direct connection, the background index builds'
// pool (IndexBuildConnections) and the listener connections (ListenerConnections). A pool added to
// the sum and not here would open at production's size in a test process whatever its budget.
func TestPoolSizesHoldEveryPoolConnectionsPerProcessCounts(t *testing.T) {
	t.Parallel()
	if got := productionPoolSizes.total() + healthPoolSize + healthRetirementAllowance + registryPoolSize + eventWakesPoolSize + ListenerConnections + HNSWFreezeConnections + IndexBuildConnections; got != ConnectionsPerProcess {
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
		Shared: 3, Rooms: 1, DocumentChecks: 1, RoomAppends: 1, Leases: 5, Outbox: 1, Relay: 1, Compaction: 1, TextTrees: 1, Horizon: 1,
		GitHubGraphQLBulk: 1, GitHubGraphQLTargeted: 1,
	}
	if sizes, err := ScaledPoolSizes(MinBudget() + 1); err != nil || sizes != minPlusOne {
		t.Errorf("budget %d, one above MinBudget: %+v, %v; want every pool at its minimum, the shared pool at 3, and the lease pool at 5", MinBudget()+1, sizes, err)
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
	database, err := Open(context.Background(), databaseURL, WithPoolBudget(budget))
	if err != nil {
		t.Fatalf("open with budget %d: %v", budget, err)
	}
	t.Cleanup(database.Pool.Close)
	pool := database.Pool
	if pool.Sizes() != want {
		t.Errorf("Sizes = %+v, want %+v", pool.Sizes(), want)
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
	for name, sized := range map[string]struct{ got, want int32 }{
		"shared":                  {pool.Config().MaxConns, want.Shared},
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
		"shared": pool.Config(),
		"rooms":  rooms.Config(),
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
	plainRequest, err := openRequestPoolAtItsShare(ctx, plain.Pool)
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
	if withIdle.Pool.Sizes() != productionPoolSizes || withIdle.Pool.Config().MaxConns != workerSharedPoolSize {
		t.Errorf("WithMaxConnIdleTime alone changed pool sizes: Sizes=%+v MaxConns=%d, want %+v and %d",
			withIdle.Pool.Sizes(), withIdle.Pool.Config().MaxConns, productionPoolSizes, workerSharedPoolSize)
	}
	request15, err := openRequestPoolAtItsShare(ctx, withIdle.Pool)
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
	if both.Pool.Sizes() != wantScaled || both.Pool.Config().MaxConns != wantScaled.Shared {
		t.Fatalf("budget+idle Sizes=%+v MaxConns=%d, want %+v and %d",
			both.Pool.Sizes(), both.Pool.Config().MaxConns, wantScaled, wantScaled.Shared)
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

//nolint:paralleltest // it selects PostgreSQL environment and service settings for the root parse.
func TestOpenWithApplicationNamePreservesExpandedConfigurationAndLaterNames(t *testing.T) {
	ctx := testwait.Context(t)
	admin := adminDatabaseURL(t)
	databaseURL := testdb.DatabaseOn(t, admin.String(), "", "dispatch_identity")
	t.Setenv("PGAPPNAME", "environment-name")
	for _, row := range []struct {
		name    string
		query   string
		options []OpenOption
		want    string
		rooms   string
		outbox  string
	}{
		{"mixed aliases and opaque options", "Application_Name=first&%61pplication_name=second& application_NAME =third&dispatch.identity_probe=literal#plus+%2B&options=-c%20application_name%3Doptions-name%20-c%20lock_timeout%3D2300ms&statement_timeout=19s", []OpenOption{WithApplicationName("root-name")}, "root-name", "root-name/dispatch-rooms", "root-name/dispatch-outbox"},
		{"explicit empty", "Application_Name=old", []OpenOption{WithApplicationName("")}, "", "dispatch-rooms", "dispatch-outbox"},
		{"last option wins", "Application_Name=old", []OpenOption{WithApplicationName("first"), WithApplicationName("root-name")}, "root-name", "root-name/dispatch-rooms", "root-name/dispatch-outbox"},
	} {
		t.Run(row.name, func(t *testing.T) {
			separator := "?"
			if strings.Contains(databaseURL, "?") {
				separator = "&"
			}
			dsn := databaseURL + separator + row.query
			before, err := PoolConfig(dsn)
			if err != nil {
				t.Fatal("parse the supplied connection configuration")
			}
			// Open stamps every root configuration's search writes (stampSearchWrites); the option under test changes nothing else.
			stampSearchWrites(before.ConnConfig)
			options := append([]OpenOption{WithPoolBudget(MinBudget())}, row.options...)
			database, err := Open(ctx, dsn, options...)
			if err != nil {
				t.Fatalf("open the named root store: %v", err)
			}
			defer database.Pool.Close()
			config := database.Pool.Config()
			if config.ConnString() != dsn {
				t.Error("opening the store changed the original connection string")
			}
			got, original := config.ConnConfig, before.ConnConfig
			if got.Host != original.Host || got.Port != original.Port || got.Database != original.Database || got.User != original.User || got.Password != original.Password ||
				got.ConnectTimeout != original.ConnectTimeout || got.SSLNegotiation != original.SSLNegotiation || got.SSLCertMode != original.SSLCertMode ||
				got.ChannelBinding != original.ChannelBinding || got.RequireAuth != original.RequireAuth ||
				got.DefaultQueryExecMode != original.DefaultQueryExecMode || got.StatementCacheCapacity != original.StatementCacheCapacity || got.DescriptionCacheCapacity != original.DescriptionCacheCapacity {
				t.Error("the identity option changed transport, authentication or query configuration")
			}
			transports := [][2]*tls.Config{{got.TLSConfig, original.TLSConfig}}
			if len(got.Fallbacks) != len(original.Fallbacks) {
				t.Fatal("the identity option changed the connection fallbacks")
			}
			for i, fallback := range original.Fallbacks {
				if got.Fallbacks[i].Host != fallback.Host || got.Fallbacks[i].Port != fallback.Port {
					t.Error("the identity option changed a fallback address")
				}
				transports = append(transports, [2]*tls.Config{got.Fallbacks[i].TLSConfig, fallback.TLSConfig})
			}
			held, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			connection := held.Hijack()
			pgConn := connection.PgConn()
			if err := pgConn.SyncConn(ctx); err != nil {
				connection.Close(ctx)
				t.Fatal("synchronize the selected connection for transport inspection")
			}
			selected, err := pgConn.Hijack()
			if err != nil {
				connection.Close(ctx)
				t.Fatal("inspect the selected connection transport")
			}
			socket := selected.Conn
			var certificates [][]byte
			if secured, ok := selected.Conn.(*tls.Conn); ok {
				for _, certificate := range secured.ConnectionState().PeerCertificates {
					certificates = append(certificates, certificate.Raw)
				}
				socket = secured.NetConn()
			}
			if err := socket.Close(); err != nil {
				t.Fatal("close the inspected connection transport")
			}
			selectedTransport := -1
			if selected.TLSConfig != nil {
				if selected.TLSConfig == selected.Config.TLSConfig {
					selectedTransport = 0
				} else {
					for i, fallback := range selected.Config.Fallbacks {
						if selected.TLSConfig == fallback.TLSConfig {
							selectedTransport = i + 1
							break
						}
					}
				}
				if selectedTransport < 0 || selectedTransport >= len(transports) {
					t.Fatal("the selected TLS transport has no configured route")
				}
			}
			for i, transport := range transports {
				actual, expected := transport[0], transport[1]
				if actual == nil || expected == nil {
					if actual != expected {
						t.Error("the identity option changed whether a transport uses TLS")
					}
					continue
				}
				if actual.ServerName != expected.ServerName || actual.InsecureSkipVerify != expected.InsecureSkipVerify ||
					actual.MinVersion != expected.MinVersion || actual.MaxVersion != expected.MaxVersion ||
					(actual.RootCAs == nil) != (expected.RootCAs == nil) || (actual.RootCAs != nil && !actual.RootCAs.Equal(expected.RootCAs)) ||
					(actual.ClientCAs == nil) != (expected.ClientCAs == nil) || (actual.ClientCAs != nil && !actual.ClientCAs.Equal(expected.ClientCAs)) ||
					!reflect.DeepEqual(actual.NextProtos, expected.NextProtos) || !reflect.DeepEqual(actual.Certificates, expected.Certificates) {
					t.Error("the identity option changed TLS verification or client certificate settings")
				}
				if (actual.VerifyPeerCertificate == nil) != (expected.VerifyPeerCertificate == nil) {
					t.Fatal("the identity option changed certificate-chain verification")
				}
				if expected.VerifyPeerCertificate != nil {
					if i == selectedTransport {
						if len(certificates) == 0 {
							t.Fatal("the selected TLS transport returned no peer certificate chain")
						}
						if (actual.VerifyPeerCertificate(certificates, nil) == nil) != (expected.VerifyPeerCertificate(certificates, nil) == nil) {
							t.Error("the identity option changed certificate-chain acceptance")
						}
					}
					if actual.VerifyPeerCertificate([][]byte{{0}}, nil) == nil || expected.VerifyPeerCertificate([][]byte{{0}}, nil) == nil {
						t.Error("certificate-chain verification accepted a malformed chain")
					}
				}
			}
			expectedParams := make(map[string]string, len(original.RuntimeParams))
			for name, value := range original.RuntimeParams {
				if !strings.EqualFold(name, "application_name") {
					expectedParams[name] = value
				}
			}
			expectedParams["application_name"] = row.want
			if !reflect.DeepEqual(got.RuntimeParams, expectedParams) {
				t.Error("the identity option changed parameters beyond the selected root name")
			}
			var application, jit, recorded, timeout string
			var scanned time.Time
			if err := database.Pool.QueryRow(ctx, `select current_setting('application_name'), current_setting('jit'), current_setting('dispatch.default_statement_timeout'), current_setting('statement_timeout'), now()`).Scan(&application, &jit, &recorded, &timeout, &scanned); err != nil {
				t.Fatal(err)
			}
			if application != row.want || jit != "off" || recorded == "" || recorded != timeout || scanned.Location() != time.UTC {
				t.Errorf("root backend identity/settings = %q %q %q/%q %v", application, jit, recorded, timeout, scanned.Location())
			}
			if value, exists := got.RuntimeParams["dispatch.identity_probe"]; exists {
				var observed string
				if err := database.Pool.QueryRow(ctx, `select current_setting('dispatch.identity_probe')`).Scan(&observed); err != nil || observed != value {
					t.Fatalf("unrelated startup data = %q, %v; want %q", observed, err, value)
				}
			}
			rooms, err := database.Pool.Rooms()
			if err != nil {
				t.Fatal(err)
			}
			if err := rooms.QueryRow(ctx, `select current_setting('application_name')`).Scan(&application); err != nil || application != row.rooms {
				t.Fatalf("room pool = %q, %v; want %q", application, err, row.rooms)
			}
			outbox, err := database.Pool.Outbox()
			if err != nil {
				t.Fatal(err)
			}
			if err := outbox.QueryRow(ctx, `select current_setting('application_name')`).Scan(&application); err != nil || application != row.outbox {
				t.Fatalf("outbox pool = %q, %v; want %q", application, err, row.outbox)
			}
			directConfig := config.ConnConfig.Copy()
			directConfig.RuntimeParams["application_name"] = "later-direct-name"
			direct, err := pgx.ConnectConfig(ctx, directConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer direct.Close(ctx)
			if err := direct.QueryRow(ctx, `select current_setting('application_name')`).Scan(&application); err != nil || application != "later-direct-name" {
				t.Fatalf("later direct config-copy connection = %q, %v", application, err)
			}
			if config.ConnConfig.RuntimeParams["application_name"] != row.want {
				t.Error("naming a direct copy changed the root configuration")
			}
		})
	}
}

func TestOpenWithoutApplicationNamePreservesSuppliedConfiguration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	admin := adminDatabaseURL(t)
	databaseURL := testdb.DatabaseOn(t, admin.String(), "", "dispatch_identity_absent")
	t.Run("supplied configuration", func(t *testing.T) {
		before, err := PoolConfig(databaseURL)
		if err != nil {
			t.Fatal("parse the supplied connection configuration")
		}
		stampSearchWrites(before.ConnConfig)
		database, err := Open(ctx, databaseURL, WithPoolBudget(MinBudget()))
		if err != nil {
			t.Fatal(err)
		}
		defer database.Pool.Close()
		if database.Pool.Config().ConnString() != databaseURL {
			t.Error("opening without an identity option changed the connection string")
		}
		if !reflect.DeepEqual(database.Pool.Config().ConnConfig.RuntimeParams, before.ConnConfig.RuntimeParams) {
			t.Error("an absent identity option changed the supplied startup parameters")
		}
	})
	t.Run("mixed-case alias", func(t *testing.T) {
		separator := "?"
		if strings.Contains(databaseURL, "?") {
			separator = "&"
		}
		dsn := databaseURL + separator + "application_name=original-name&Application_Name=other-name"
		before, err := PoolConfig(dsn)
		if err != nil {
			t.Fatal("parse the supplied connection configuration")
		}
		stampSearchWrites(before.ConnConfig)
		database, err := Open(ctx, dsn, WithPoolBudget(MinBudget()))
		if err != nil {
			t.Fatal(err)
		}
		defer database.Pool.Close()
		if database.Pool.Config().ConnString() != dsn {
			t.Error("opening without an identity option changed the connection string")
		}
		if !reflect.DeepEqual(database.Pool.Config().ConnConfig.RuntimeParams, before.ConnConfig.RuntimeParams) {
			t.Error("an absent identity option normalized the supplied aliases")
		}
	})
}

// A connection string that asks for a pool size is refused rather than quietly overridden,
// and the question is put to pgx's own parser rather than to the string. Every row here is a
// shape pgx accepts: a keyword may be separated from its "=" by whitespace, and a value may be
// quoted or backslash-escaped and may contain the parameter's own name. A scanner gets the
// first wrong in the dangerous direction - the pool is silently pinned and the refusal never
// fires - and the last two wrong in the worse one, refusing to boot on a valid password.
func TestOpenRefusesAConnectionStringThatSetsThePoolSize(t *testing.T) {
	t.Parallel()
	// An empty database of the test's own: the rows read only pgx's parse of the URL, and the
	// last opens a pool and pings, which needs a database but no schema.
	admin := adminDatabaseURL(t)
	base := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	withPoolSize, err := url.Parse(base)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database URL does not parse")
	}
	query := withPoolSize.Query()
	query.Set(poolSizeParam, "4")
	withPoolSize.RawQuery = query.Encode()

	// The rows that must not be refused point at a closed port: the observable is whether the
	// refusal fired, not whether the credentials are real.
	unreachable := "host=127.0.0.1 port=1 "
	for name, tc := range map[string]struct {
		databaseURL string
		refused     bool
	}{
		"url query":            {withPoolSize.String(), true},
		"keyword value":        {"host=127.0.0.1 " + poolSizeParam + "=4", true},
		"keyword value spaced": {"host=127.0.0.1 " + poolSizeParam + " = 4", true},
		"quoted value containing the parameter": {
			unreachable + "password='a " + poolSizeParam + "=1 b'", false,
		},
		"escaped value containing the parameter": {
			unreachable + `password=a\ ` + poolSizeParam + `=1`, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			store, err := Open(context.Background(), tc.databaseURL)
			if err == nil {
				testwait.Returns(t, "every connection of the pool the parameter opened to come back, so the pool closes", store.Pool.Close)
			}
			refused := err != nil &&
				strings.Contains(err.Error(), poolSizeParam) &&
				strings.Contains(err.Error(), strconv.Itoa(workerSharedPoolSize))
			if refused != tc.refused {
				t.Fatalf("refused = %v, want %v; open returned %v", refused, tc.refused, err)
			}
			// A row that must not be refused has to reach the dial. Reading `refused` off
			// the message alone would pass a detector that rejected a valid quoted
			// password as unparseable, which is the same boot outage under another name.
			var unparsed *pgconn.ParseConfigError
			if !tc.refused && errors.As(err, &unparsed) {
				t.Fatalf("connection string rejected at the parse, want it to reach the dial: %v", err)
			}
		})
	}

	// A test budget still refuses the parameter, naming its selected shared ceiling rather than
	// production's size.
	budget := MinBudget()
	scaled, err := ScaledPoolSizes(budget)
	if err != nil {
		t.Fatal(err)
	}
	withBudget, err := Open(context.Background(), withPoolSize.String(), WithPoolBudget(budget))
	if err == nil {
		testwait.Returns(t, "every connection of the pool the parameter and budget opened to come back, so the pool closes", withBudget.Pool.Close)
	}
	if err == nil || !strings.Contains(err.Error(), poolSizeParam) || !strings.Contains(err.Error(), fmt.Sprintf("the selected pool ceiling is %d.", scaled.Shared)) {
		t.Fatalf("with budget %d: open returned %v, want the refusal naming %s and the selected shared ceiling %d", budget, err, poolSizeParam, scaled.Shared)
	}

	store, err := Open(context.Background(), base)
	if err != nil {
		t.Fatalf("open without %s: %v", poolSizeParam, err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the pool opened without "+poolSizeParam+" to come back, so the pool closes", store.Pool.Close)
	})
}
