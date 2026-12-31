package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

func TestEveryPoolOfThePoolTypeHasARoleRow(t *testing.T) {
	t.Parallel()
	poolType := reflect.TypeFor[*pgxpool.Pool]()
	var wantFields = map[string]int{"registry": 1, "hnswFreeze": 1, "": 1, "relay": 1}
	for field := range reflect.TypeFor[Pool]().Fields() {
		if field.Type == poolType {
			wantFields[field.Name] = 1
		}
	}
	var listeners = map[string]string{
		"dispatch-listener test":        "listener: hub",
		"dispatch-sender test":          "listener: room-sync sender",
		"dispatch-event-relay":          "listener: event relay",
		"dispatch-delivery-hub":         "listener: delivery hub",
		"dispatch-outbox-listen":        "listener: outbox LISTEN",
		"dispatch-commit-stamps-listen": "listener: commit stamps",
		"dispatch-commit-stamps":        "listener: commit stamps sender",
	}
	wantFields["listen"] = len(listeners)
	for dialName, rowName := range listeners {
		kind, ok := listenerKind(dialName)
		if !ok || poolTable[kind].Name != rowName || poolTable[kind].Field != "listen" {
			t.Errorf("listener %q does not map to %q in the budget", dialName, rowName)
		}
	}
	wantSettings := map[string]string{
		"shared":            "DISPATCH_POOL_SIZE_SHARED",
		"rooms":             "DISPATCH_POOL_SIZE_ROOMS",
		"room appends":      "DISPATCH_POOL_SIZE_ROOM_APPENDS",
		"compaction":        "DISPATCH_POOL_SIZE_COMPACTION",
		"event horizon":     "DISPATCH_POOL_SIZE_EVENT_HORIZON",
		"outbox":            "DISPATCH_POOL_SIZE_OUTBOX",
		"display tree fill": "DISPATCH_POOL_SIZE_TEXT_TREES",
		"lease":             "DISPATCH_POOL_SIZE_LEASES",
	}
	wantFixed := map[string]int{"GitHub bulk GraphQL": githubGraphQLLanePoolSize, "GitHub targeted GraphQL": githubGraphQLLanePoolSize, "delivery relay": relayPoolSize, "document checks": DocumentChecksPoolSize, "background index builds": IndexBuildConnections}
	rows := PoolTable()
	if len(rows) != 24 {
		t.Errorf("pool inventory has %d rows, want 24", len(rows))
	}
	seen := make(map[string]bool)
	for _, row := range rows {
		if seen[row.Name] {
			t.Errorf("pool %q appears twice in the budget", row.Name)
		}
		seen[row.Name] = true
		wantFields[row.Field]--
		if row.Roles == 0 || row.Roles&^roles.All != 0 {
			t.Errorf("pool %q has invalid roles: %#x", row.Name, uint8(row.Roles))
		}
		if setting, configurable := wantSettings[row.Name]; configurable {
			if !row.Configurable || row.Setting != setting || row.Default <= 0 || row.FloorFor(roles.All) <= 0 {
				t.Errorf("pool %q: expected a configurable row with %s and a positive default and floor, got %+v", row.Name, setting, row)
			}
			delete(wantSettings, row.Name)
		} else if row.Configurable || row.Setting != "" || row.Default != cmp.Or(wantFixed[row.Name], 1) || row.Floor != 0 {
			t.Errorf("pool %q: expected a fixed row with %d connections, got %+v", row.Name, cmp.Or(wantFixed[row.Name], 1), row)
		}
	}
	for field, missing := range wantFields {
		if missing != 0 {
			t.Errorf("field %q is missing %d rows (negative means extra rows)", field, missing)
		}
	}
	if len(wantSettings) != 0 {
		t.Errorf("missing configurable rows: %v", wantSettings)
	}
	rows[0].Name = "changed copy"
	if PoolTable()[0].Name == rows[0].Name {
		t.Error("PoolTable exposes its own storage")
	}
}

func TestConnectionsForEachRoleSetCountsEachPoolOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		set          roles.Set
		connections  int
		leaseCallers int
	}{
		{roles.Of(roles.API), 80, 0},
		{roles.Of(roles.Rooms), 72, 0},
		{roles.Of(roles.Worker), 142, 50},
		{roles.Of(roles.API, roles.Rooms), 80, 0},
		{roles.Of(roles.API, roles.Worker), 144, 50},
		{roles.Of(roles.Rooms, roles.Worker), 142, 50},
		{roles.All, 144, 50},
	} {
		t.Run(tc.set.String(), func(t *testing.T) {
			if got := LeaseCallersFor(tc.set); got != tc.leaseCallers {
				t.Errorf("LeaseCallersFor = %d, want %d", got, tc.leaseCallers)
			}
			defaults := DefaultPoolSizes(tc.set)
			for _, sizes := range []PoolSizes{{}, defaults} {
				if got := ConnectionsFor(tc.set, sizes); got != tc.connections {
					t.Errorf("ConnectionsFor = %d, want %d", got, tc.connections)
				}
			}
			for _, change := range []struct {
				kind     poolKind
				openedBy roles.Set
			}{
				{sharedPool, roles.All},
				{roomsPool, roles.All},
				{roomAppendsPool, roles.All},
				{compactionPool, roles.All},
				{horizonPool, roles.Of(roles.API, roles.Worker)},
				{outboxPool, roles.Of(roles.Worker)},
				{textTreesPool, roles.Of(roles.Worker)},
				{leasesPool, roles.Of(roles.Worker)},
			} {
				row := poolTable[change.kind]
				opened := tc.set&change.openedBy != 0
				if size := *defaults.field(change.kind); (size != nil && *size > 0) != opened || size != nil && *size != row.DefaultFor(tc.set) {
					t.Errorf("default for %s: %v, want size %d when open (%t), none otherwise", row.Name, size, row.DefaultFor(tc.set), opened)
				}
				const delta = 5
				var override PoolSizes
				*override.field(change.kind) = new(row.DefaultFor(tc.set) + delta)
				if !opened {
					checkPoolError(t, override.Check(tc.set), row.Setting, row.Name, "roles "+tc.set.String())
					continue
				}
				if err := override.Check(tc.set); err != nil {
					t.Errorf("increasing %s by %d was refused: %v", row.Name, delta, err)
				}
				if got, want := ConnectionsFor(tc.set, override), tc.connections+delta; got != want {
					t.Errorf("ConnectionsFor after increasing %s by %d = %d, want %d", row.Name, delta, got, want)
				}
			}
		})
	}
}

func TestConnectionsForAllIsConnectionsPerProcess(t *testing.T) {
	t.Parallel()
	if got := ConnectionsFor(roles.All, DefaultPoolSizes(roles.All)); got != ConnectionsPerProcess {
		t.Errorf("all roles need %d connections, but ConnectionsPerProcess is %d", got, ConnectionsPerProcess)
	}
	if got := LeaseCallersFor(roles.All); got != LeasePoolSize {
		t.Errorf("all roles declare %d lease callers, but LeasePoolSize is %d", got, LeasePoolSize)
	}
	if got := (PoolSizes{}).effective(roles.All).limits(); got != productionPoolSizes {
		t.Errorf("all roles open their pools at %+v by default, but a test budget scales from %+v", got, productionPoolSizes)
	}
}

// DISPATCH_POOL_SIZE_SHARED counts the background index builds' pool where the roles include
// worker, whether it is set or left at its default of sharedPoolSize in every role set: the shared
// pool and that pool hold together the size the setting gives, so a worker process that sets 16
// opens 110 connections. The control is a rule that keeps a set size as set, under which that
// process opens the six beside it, 116.
func TestAWorkerProcessGivesTheBackgroundIndexBuildsPoolOutOfItsSharedSize(t *testing.T) {
	t.Parallel()
	for set := roles.Set(1); set <= roles.All; set++ {
		if got := poolTable[sharedPool].DefaultFor(set); got != sharedPoolSize {
			t.Errorf("%s: the shared setting's default is %d, want %d", set, got, sharedPoolSize)
		}
		for _, tc := range []struct {
			sizes   PoolSizes
			setting int
		}{{PoolSizes{}, sharedPoolSize}, {PoolSizes{Shared: new(16)}, 16}} {
			t.Run(fmt.Sprintf("%s/%d", set, tc.setting), func(t *testing.T) {
				sizes := tc.sizes.effective(set)
				wantShared, wantBuilds := tc.setting, 0
				if set.Has(roles.Worker) {
					wantShared, wantBuilds = tc.setting-IndexBuildConnections, IndexBuildConnections
				}
				if sizes[sharedPool] != wantShared || sizes[indexBuildsPool] != wantBuilds {
					t.Errorf("shared pool %d and background index builds' pool %d, want %d and %d",
						sizes[sharedPool], sizes[indexBuildsPool], wantShared, wantBuilds)
				}
				if got, want := ConnectionsFor(set, tc.sizes), ConnectionsFor(set, PoolSizes{})-sharedPoolSize+tc.setting; got != want {
					t.Errorf("ConnectionsFor = %d, want the %d a shared pool of %d alone opened", got, want, tc.setting)
				}
			})
		}
	}
	if got := ConnectionsFor(roles.Of(roles.Worker), PoolSizes{Shared: new(16)}); got != 110 {
		t.Errorf("a worker process with DISPATCH_POOL_SIZE_SHARED=16 opens %d connections, want 110", got)
	}
}

func TestATestBudgetHoldsEachPoolOfARoleSetToTheLesserSize(t *testing.T) {
	t.Parallel()
	scaled, err := ScaledPoolSizes(MinBudget() + 10)
	if err != nil {
		t.Fatal(err)
	}
	ceiling := scaled.fields()
	for _, tc := range []struct {
		set   roles.Set
		sizes PoolSizes
	}{
		{roles.All, PoolSizes{}},
		{roles.Of(roles.Rooms), PoolSizes{}},
		{roles.Of(roles.Worker), PoolSizes{Shared: new(10), Leases: new(40)}},
		{roles.Of(roles.API), PoolSizes{Rooms: new(1)}},
	} {
		t.Run(tc.set.String(), func(t *testing.T) {
			full := tc.sizes.effective(tc.set)
			held := full.within(scaled)
			limits := held.limits()
			got := limits.fields()
			for i, kind := range limitKinds {
				want := min(full[kind], int(*ceiling[i]))
				if held[kind] != want || int(*got[i]) != want {
					t.Errorf("%s: held at %d (Sizes %d), want the lesser of %d and the budget's %d",
						poolTable[kind].Name, held[kind], *got[i], full[kind], *ceiling[i])
				}
			}
			for kind := range poolKindCount {
				if !slices.Contains(limitKinds[:], kind) && held[kind] != full[kind] {
					t.Errorf("%s: a budget changed a fixed row from %d to %d", poolTable[kind].Name, full[kind], held[kind])
				}
			}
		})
	}
}

// Each configurable pool of a store of every role opens at the size its setting gives, and the
// shared pool, as in every process whose roles include worker, at its setting less the background
// index builds' pool (IndexBuildConnections). The control is a shared pool opened at its setting.
func TestEachPoolOpensAtTheSizeItsSettingGives(t *testing.T) {
	t.Parallel()
	sizes := PoolSizes{
		Shared: new(12), Rooms: new(2), RoomAppends: new(3), Compaction: new(3),
		EventHorizon: new(3), Outbox: new(3), TextTrees: new(3), Leases: new(LeaseCallersFor(roles.All) + 1),
	}
	p := openRolePoolStore(t, testDatabaseURL(t), WithPoolSizes(sizes)).Pool
	for _, pc := range roleTestPools(p) {
		row := poolTable[pc.kind]
		if !row.Configurable {
			continue
		}
		t.Run(row.Name, func(t *testing.T) {
			size := *sizes.field(pc.kind)
			if size == nil || *size == row.Default {
				t.Fatal("the test must override the default size")
			}
			want := *size
			if pc.kind == sharedPool {
				want -= IndexBuildConnections
			}
			if got := openTestPool(t, pc.open).Stat().MaxConns(); int(got) != want {
				t.Errorf("MaxConns = %d, want %d", got, want)
			}
		})
	}
}

func TestEveryPoolKeepsAConnectionForHoursNotOne(t *testing.T) {
	t.Parallel()
	p := openTestStore(t).Pool
	request, err := OpenRequestPool(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	for _, pc := range roleTestPools(p) {
		openTestPool(t, pc.open)
	}
	openTestPool(t, p.listenerPool)
	for _, bulk := range []bool{true, false} {
		openTestPool(t, func() (*pgxpool.Pool, error) { return p.githubGraphQLPool(bulk) })
	}
	if err := p.OpenRelay(); err != nil {
		t.Fatal(err)
	}
	registry, err := p.RegistryConfig()
	if err != nil {
		t.Fatal(err)
	}
	configs := map[string]*pgxpool.Config{"request": request.pool.Config(), "relay": p.relay.Load().Config(), "registry": registry}
	for field, value := range reflect.ValueOf(p).Elem().Fields() {
		if field.Type != reflect.TypeFor[*pgxpool.Pool]() {
			continue
		}
		if value.IsNil() {
			t.Errorf("this test opens no pool for the field %s", field.Name)
			continue
		}
		configs[field.Name] = (*pgxpool.Pool)(value.UnsafePointer()).Config()
	}
	for name, config := range configs {
		if config.MaxConnLifetime != 8*time.Hour || config.MaxConnLifetimeJitter != 2*time.Hour {
			t.Errorf("the %s pool keeps a connection %v and up to %v more, want 8h and up to 2h", name, config.MaxConnLifetime, config.MaxConnLifetimeJitter)
		}
	}
}

func TestAConnectionLifetimeInTheDatabaseURLReplacesTheDefault(t *testing.T) {
	t.Parallel()
	dsn := testDatabaseURL(t)
	for _, declared := range []struct {
		params           map[string]string
		lifetime, jitter time.Duration
	}{
		{map[string]string{connLifetimeParam: "1h"}, time.Hour, 0},
		{map[string]string{connLifetimeParam: "30m", connLifetimeJitterParam: "5m"}, 30 * time.Minute, 5 * time.Minute},
		{map[string]string{connLifetimeJitterParam: "5m"}, 8 * time.Hour, 5 * time.Minute},
	} {
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("the test database URL does not parse")
		}
		query := parsed.Query()
		for name, value := range declared.params {
			query.Set(name, value)
		}
		parsed.RawQuery = query.Encode()
		config := openRolePoolStore(t, parsed.String()).Pool.Config()
		if config.MaxConnLifetime != declared.lifetime || config.MaxConnLifetimeJitter != declared.jitter {
			t.Errorf("with %v the pool keeps a connection %v and up to %v more, want %v and up to %v",
				declared.params, config.MaxConnLifetime, config.MaxConnLifetimeJitter, declared.lifetime, declared.jitter)
		}
	}
}

func TestOpenGivesThePoolOfEveryRequestTheWholeSharedSize(t *testing.T) {
	t.Parallel()
	dsn := testDatabaseURL(t)
	api, rooms, worker := roles.Of(roles.API), roles.Of(roles.Rooms), roles.Of(roles.Worker)
	for _, set := range []roles.Set{api, rooms, worker, api | rooms, api | worker, rooms | worker, roles.All} {
		byDefault, smallest := int32(48), 3
		if set.Has(roles.Worker) {
			byDefault, smallest = 42, 9
		}
		for _, tc := range []struct {
			name  string
			sizes PoolSizes
			want  int32
		}{
			{"default", PoolSizes{}, byDefault},
			{"smallest", PoolSizes{Shared: new(smallest)}, 3},
		} {
			t.Run(set.String()+"/"+tc.name, func(t *testing.T) {
				pool := openRolePoolStore(t, dsn, WithRoles(set), WithPoolSizes(tc.sizes)).Pool
				stats := pool.Stats()
				if len(stats) != 1 || stats[0].Name != "requests" || stats[0].Stat.MaxConns() != tc.want {
					t.Errorf("Stats = %+v, want the pool %q alone, of %d connections", stats, "requests", tc.want)
				}
			})
		}
	}
}

func TestTheSharedPoolIsDividedByWhatAProcessServes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		set                     roles.Set
		shared, request, system int
	}{
		{roles.All, 48, 31, 11},
		{roles.Of(roles.API, roles.Rooms), 48, 35, 13},
		{roles.Of(roles.Rooms), 48, 35, 13},
		{roles.Of(roles.API, roles.Rooms), 4, 2, 2},
		{roles.Of(roles.API, roles.Rooms), 3, 1, 2},
		{roles.Of(roles.API, roles.Worker), 102, 70, 26},
		{roles.All, 10, 2, 2},
		{roles.All, 9, 1, 2},
		{roles.All, 22, 12, 4},
		{roles.Of(roles.Worker), 48, 2, 40},
		{roles.Of(roles.Worker), 10, 2, 2},
		{roles.Of(roles.Worker), 9, 2, 1},
	} {
		if request, system := SharedPartsFor(tc.set, PoolSizes{Shared: new(tc.shared)}); request != tc.request || system != tc.system {
			t.Errorf("%s with a shared pool of %d: %d for requests and %d for the server's own work, want %d and %d",
				tc.set, tc.shared, request, system, tc.request, tc.system)
		}
	}
}

func TestAPoolSizeBelowItsFloorOrForAPoolTheRolesDoNotOpenIsRefused(t *testing.T) {
	t.Parallel()
	workerShared := []string{"background index builds", "9 or more", "unset it"}
	for _, tc := range []struct {
		kind  poolKind
		set   roles.Set
		floor int
		words []string
	}{
		{sharedPool, roles.All, 9, workerShared},
		{sharedPool, roles.Of(roles.Worker), 9, workerShared},
		{sharedPool, roles.Of(roles.API), 3, nil},
		{roomsPool, roles.All, 1, nil},
		{roomAppendsPool, roles.All, 1, nil},
		{compactionPool, roles.All, 1, nil},
		{horizonPool, roles.All, 1, nil},
		{outboxPool, roles.All, 2, nil},
		{textTreesPool, roles.All, 1, nil},
		{leasesPool, roles.All, LeaseCallersFor(roles.All), nil},
		{leasesPool, roles.Of(roles.Worker), LeaseCallersFor(roles.Of(roles.Worker)), nil},
		{leasesPool, roles.Of(roles.API), LeaseCallersFor(roles.Of(roles.API)), nil},
	} {
		row := poolTable[tc.kind]
		t.Run(row.Name+"/"+tc.set.String(), func(t *testing.T) {
			var sizes PoolSizes
			*sizes.field(tc.kind) = new(tc.floor)
			if err := sizes.Check(tc.set); err != nil {
				t.Errorf("size at floor %d was refused: %v", tc.floor, err)
			}
			*sizes.field(tc.kind) = new(tc.floor - 1)
			err := sizes.Check(tc.set)
			checkPoolError(t, err, append([]string{row.Setting, row.Name, fmt.Sprintf("size %d", tc.floor-1), fmt.Sprintf("floor of %d", tc.floor)}, tc.words...)...)
		})
	}
	for _, tc := range []struct {
		kind poolKind
		set  roles.Set
	}{
		{outboxPool, roles.Of(roles.API)},
		{horizonPool, roles.Of(roles.Rooms)},
		{leasesPool, roles.Of(roles.API)},
		{leasesPool, roles.Of(roles.API, roles.Rooms)},
	} {
		row := poolTable[tc.kind]
		t.Run(row.Name+" outside "+tc.set.String(), func(t *testing.T) {
			var sizes PoolSizes
			*sizes.field(tc.kind) = new(row.Default)
			err := sizes.Check(tc.set)
			if !errors.Is(err, ErrPoolOutsideRoles) {
				t.Errorf("Check = %v, want ErrPoolOutsideRoles", err)
			}
			checkPoolError(t, err, row.Setting, row.Name, "roles "+tc.set.String())
		})
	}
}

func TestOpenRefusesAPoolSizeInTheURLAndNamesItsSetting(t *testing.T) {
	t.Parallel()
	s, err := Open(t.Context(), "postgres://legion_test@127.0.0.1/db?pool_max_conns=invalid")
	if s != nil {
		s.Pool.Close()
	}
	checkPoolError(t, err, "pool_max_conns", "DISPATCH_POOL_SIZE_SHARED")
}

func TestAPoolOutsideTheProcessesRolesIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worker := roles.Of(roles.Worker)
	callers := NewLeaseCallers(worker)
	leases, err := callers.For("search text versions fill")
	if err != nil {
		t.Fatalf("reserve a caller before opening the database: %v", err)
	}
	declared := []string{"search text versions fill", "search text versions fill hold renewal"}
	fill, err := callers.ForAll(declared[1:]...)
	if err != nil {
		t.Fatalf("reserve the worker keyword fill's renewal caller: %v", err)
	}
	beforeOpen, err := leases.Acquire(ctx)
	if err == nil {
		beforeOpen.Release()
		t.Fatal("acquired a lease connection before opening the database")
	}
	checkPoolError(t, err, "not attached")
	if err := fill.QueryRow(ctx, "select 1").Scan(new(int)); err == nil {
		t.Fatal("QueryRow did not propagate the unattached registry error")
	}

	dsn := testDatabaseURL(t)
	workerPool := openRolePoolStore(t, dsn, WithRoles(worker), WithLeaseCallers(callers)).Pool
	if got, err := workerPool.Leases(); got != callers || err != nil {
		t.Fatalf("Leases = %p, %v; want the original registry %p", got, err, callers)
	}
	if workerPool.leases != nil {
		t.Fatal("attaching a lease registry opened its database pool before first use")
	}
	if err := workerPool.UseLeaseCallers(NewLeaseCallers(roles.Of(roles.Rooms))); err == nil {
		t.Fatal("a worker pool accepted a rooms registry")
	}
	if _, err := workerPool.TextTrees(); err != nil {
		t.Fatal(err)
	}
	if _, err := workerPool.Outbox(); err != nil {
		t.Fatal(err)
	}
	openTestPool(t, workerPool.Rooms)
	openTestPool(t, workerPool.Horizon)
	leaseConn, err := leases.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire after attaching the registry: %v", err)
	}
	leaseConn.Release()
	if got, want := int(leases.Stat().MaxConns()), LeaseCallersFor(worker); got != want {
		t.Errorf("worker lease pool has %d connections, want %d", got, want)
	}
	if err := callers.Complete(declared); err != nil {
		t.Fatalf("the declared worker callers were refused: %v", err)
	}
	if _, err := callers.For("delivery resume"); err != nil {
		t.Fatalf("reserve undeclared name for Complete to check: %v", err)
	}
	checkLeaseRefusal(t, callers.Complete(declared), worker, callers.Reserved(), declared, `undeclared: ["delivery resume"]`)
	for _, set := range []roles.Set{roles.Of(roles.API), roles.Of(roles.Rooms), roles.Of(roles.API, roles.Rooms)} {
		pool := openRolePoolStore(t, dsn, WithRoles(set)).Pool
		registry, err := pool.Leases()
		if err != nil {
			t.Fatal(err)
		}
		reservation, err := registry.For("undeclared test caller")
		if err != nil {
			t.Fatal(err)
		}
		_, err = reservation.Acquire(ctx)
		checkOutsideRoles(t, err, "lease", set)
		if pool.leases != nil || pool.Sizes().Leases != 0 || poolTable[leasesPool].FloorFor(set) != 0 {
			t.Errorf("%s opened a lease pool or has a nonzero lease default/floor", set)
		}
	}
	api := roles.Of(roles.API)
	apiPool := openRolePoolStore(t, dsn, WithRoles(api)).Pool
	_, err = apiPool.TextTrees()
	checkOutsideRoles(t, err, "display tree fill", api)
	_, err = apiPool.Outbox()
	checkOutsideRoles(t, err, "outbox", api)
	_, err = apiPool.IndexBuilds()
	checkOutsideRoles(t, err, "background index builds", api)
	checkListenerOutsideRoles(t, apiPool, OutboxListenerApplicationName, "listener: outbox LISTEN", api)

	rooms := roles.Of(roles.Rooms)
	roomsPool := openRolePoolStore(t, dsn, WithRoles(rooms)).Pool
	_, err = roomsPool.Horizon()
	checkOutsideRoles(t, err, "event horizon", rooms)
	checkListenerOutsideRoles(t, roomsPool, RelayListenerApplicationName, "listener: event relay", rooms)
	checkListenerOutsideRoles(t, roomsPool, DeliveryHubListenerApplicationName, "listener: delivery hub", rooms)

	workerPool.Close()
	if _, err := workerPool.Leases(); !errors.Is(err, ErrPoolClosed) {
		t.Errorf("Leases after Close = %v, want ErrPoolClosed", err)
	}
	if _, err := leases.Pool(); !errors.Is(err, ErrPoolClosed) {
		t.Errorf("opening a reservation after Close = %v, want ErrPoolClosed", err)
	}
}

func TestEachSeparatePoolNamesItsConnections(t *testing.T) {
	dsn, err := url.Parse(testDatabaseURL(t))
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	t.Setenv("PGAPPNAME", "")
	for _, base := range []string{"", "x"} {
		name := "bare"
		if base != "" {
			name = "prefixed"
		}
		t.Run(name, func(t *testing.T) {
			q := dsn.Query()
			q.Del("application_name")
			q.Set("pool_min_conns", "2")
			q.Set("pool_min_idle_conns", "2")
			if base != "" {
				q.Set("application_name", base)
			}
			configured := *dsn
			configured.RawQuery = q.Encode()
			p := openRolePoolStore(t, configured.String()).Pool
			prefixed := func(name string) string {
				if base == "" {
					return name
				}
				return base + "/" + name
			}
			for _, pc := range roleTestPools(p) {
				want := base
				if pc.kind != sharedPool {
					want = prefixed(pc.applicationName)
				}
				checkSessionApplicationName(t, want, openTestPool(t, pc.open).QueryRow)
			}
			config, err := p.RegistryConfig()
			if err != nil {
				t.Fatalf("RegistryConfig: %v", err)
			}
			if config.MaxConns != 1 || config.MinConns != 0 || config.MinIdleConns != 0 {
				t.Errorf("registry max/min/min idle = %d/%d/%d, want 1/0/0", config.MaxConns, config.MinConns, config.MinIdleConns)
			}
			registry := openTestPool(t, func() (*pgxpool.Pool, error) { return pgxpool.NewWithConfig(t.Context(), config) })
			t.Cleanup(registry.Close)
			checkSessionApplicationName(t, prefixed("dispatch-registry"), registry.QueryRow)
			for _, listener := range []struct {
				name string
				want string
			}{
				{RelayListenerApplicationName, prefixed("dispatch-event-relay")},
				{DeliveryHubListenerApplicationName, prefixed("dispatch-delivery-hub")},
				{OutboxListenerApplicationName, prefixed("dispatch-outbox-listen")},
				{CommitStampsListenerApplicationName, prefixed("dispatch-commit-stamps-listen")},
				{CommitStampsSenderApplicationName, prefixed("dispatch-commit-stamps")},
				{"dispatch-listener test", "dispatch-listener test"},
				{"dispatch-sender test", "dispatch-sender test"},
				{"custom test", "custom test"},
			} {
				t.Run(listener.name, func(t *testing.T) {
					conn, err := p.Dedicated(t.Context(), listener.name)
					if err != nil {
						t.Fatalf("Dedicated(%q): %v", listener.name, err)
					}
					t.Cleanup(func() { _ = conn.Close(context.Background()) })
					checkSessionApplicationName(t, listener.want, conn.QueryRow)
				})
			}
		})
	}
}

func checkSessionApplicationName(t *testing.T, want string, query func(context.Context, string, ...any) pgx.Row) {
	t.Helper()
	var got string
	if err := query(t.Context(), "show application_name").Scan(&got); err != nil {
		t.Fatalf("read application_name (want %q): %v", want, err)
	}
	if got != want {
		t.Errorf("application_name = %q, want %q", got, want)
	}
}

func checkListenerOutsideRoles(t *testing.T, pool *Pool, appName, rowName string, set roles.Set) {
	t.Helper()
	conn, err := pool.Dedicated(t.Context(), appName)
	if conn != nil {
		_ = conn.Close(t.Context())
	}
	checkOutsideRoles(t, err, rowName, set)
}

func checkOutsideRoles(t *testing.T, err error, poolName string, set roles.Set) {
	t.Helper()
	if !errors.Is(err, ErrPoolOutsideRoles) {
		t.Errorf("open %s: %v, want ErrPoolOutsideRoles", poolName, err)
	}
	checkPoolError(t, err, "pool "+poolName, "roles "+set.String())
}

func checkPoolError(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("pool request succeeded, want an error containing %q", parts)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not contain %q", err, part)
		}
	}
}

func openRolePoolStore(t *testing.T, dsn string, opts ...OpenOption) *Store {
	t.Helper()
	s, err := Open(t.Context(), dsn, opts...)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Pool.Close)
	return s
}

func openTestPool(t *testing.T, open func() (*pgxpool.Pool, error)) *pgxpool.Pool {
	t.Helper()
	pool, err := open()
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	return pool
}

type testPoolOpener struct {
	kind            poolKind
	applicationName string
	open            func() (*pgxpool.Pool, error)
}

func roleTestPools(p *Pool) []testPoolOpener {
	unwrap := func(open func() (*Pool, error)) func() (*pgxpool.Pool, error) {
		return func() (*pgxpool.Pool, error) {
			pool, err := open()
			if err != nil {
				return nil, err
			}
			return pool.pool, nil
		}
	}
	return []testPoolOpener{
		{sharedPool, "", func() (*pgxpool.Pool, error) { return p.pool, nil }},
		{roomsPool, "dispatch-rooms", p.Rooms},
		{documentChecksPool, "dispatch-document-checks", p.DocumentChecks},
		{roomAppendsPool, "dispatch-room-appends", p.RoomAppends},
		{compactionPool, "dispatch-compaction", p.Compaction},
		{horizonPool, "dispatch-horizon", p.Horizon},
		{outboxPool, "dispatch-outbox", unwrap(p.Outbox)},
		{textTreesPool, "dispatch-text-trees", unwrap(p.TextTrees)},
		{indexBuildsPool, "dispatch-background-builds", p.IndexBuilds},
		{healthPool, "dispatch-health", p.healthPool},
		{leasesPool, "dispatch-leases", func() (*pgxpool.Pool, error) {
			callers, err := p.Leases()
			if err != nil {
				return nil, err
			}
			lease, err := callers.For("test caller")
			if err != nil {
				return nil, err
			}
			return lease.Pool()
		}},
	}
}
