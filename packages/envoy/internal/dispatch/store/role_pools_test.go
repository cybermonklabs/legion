//go:build testhooks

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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/roles/rolestest"
)

func TestEveryPoolOfThePoolTypeHasARoleRow(t *testing.T) {
	t.Parallel()
	poolType := reflect.TypeFor[*pgxpool.Pool]()
	var wantFields = map[string]int{"registry": 1, "hnswFreeze": 1, "": 1, "relay": 1, "live": 1}
	for field := range reflect.TypeFor[Pool]().Fields() {
		if field.Type == poolType {
			wantFields[field.Name] = 1
		}
	}
	var listeners = map[string]string{
		"dispatch-listener test": "listener: hub",
		"dispatch-outbox-listen": "listener: outbox LISTEN",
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
	wantFixed := map[string]int{"GitHub bulk GraphQL": githubGraphQLLanePoolSize, "GitHub targeted GraphQL": githubGraphQLLanePoolSize, "delivery relay": relayPoolSize, "document checks": DocumentChecksPoolSize, "background index builds": IndexBuildConnections, "live pages": LivePoolSize}
	rows := PoolTable()
	if len(rows) != 21 {
		t.Errorf("pool inventory has %d rows, want 21", len(rows))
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

// TestTheDeclaredCallersOfEachRoleSetAreTheStoresCount holds the lease count to the jobs that take a lease.
func TestConnectionsForEachRoleSetCountsEachPoolOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		set          roles.Set
		connections  int
		leaseCallers int
	}{
		{rolestest.Of(roles.API), 76, 0},
		{rolestest.Of(roles.Rooms), 70, 0},
		{rolestest.Of(roles.Worker), 141, 51},
		{rolestest.Of(roles.API, roles.Rooms), 76, 0},
		{rolestest.Of(roles.API, roles.Worker), 141, 51},
		{rolestest.Of(roles.Rooms, roles.Worker), 141, 51},
		{roles.All, 141, 51},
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
				{horizonPool, rolestest.Of(roles.API, roles.Worker)},
				{outboxPool, rolestest.Of(roles.Worker)},
				{textTreesPool, rolestest.Of(roles.Worker)},
				{leasesPool, rolestest.Of(roles.Worker)},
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

// DISPATCH_POOL_SIZE_SHARED counts the live pages' pool where the roles include api or rooms, and the
// background index builds' pool where they include worker, whether it is set or left at its default of
// sharedPoolSize in every role set: the shared pool and those pools hold together the size the setting
// gives, so a worker process that sets 20 opens 113 connections. The control is a rule that keeps a set
// size as set, under which that process opens the six of its index builds beside it, 119.
func TestTheSharedSizeHoldsTheLivePagesAndTheIndexBuildsPools(t *testing.T) {
	t.Parallel()
	for set := roles.Set(1); set <= roles.All; set++ {
		if got := poolTable[sharedPool].DefaultFor(set); got != sharedPoolSize {
			t.Errorf("%s: the shared setting's default is %d, want %d", set, got, sharedPoolSize)
		}
		for _, tc := range []struct {
			sizes   PoolSizes
			setting int
		}{{PoolSizes{}, sharedPoolSize}, {PoolSizes{Shared: new(20)}, 20}} {
			t.Run(fmt.Sprintf("%s/%d", set, tc.setting), func(t *testing.T) {
				sizes := tc.sizes.effective(set)
				wantLive, wantBuilds := 0, 0
				if set.Has(roles.API) || set.Has(roles.Rooms) {
					wantLive = LivePoolSize
				}
				if set.Has(roles.Worker) {
					wantBuilds = IndexBuildConnections
				}
				if wantShared := tc.setting - wantLive - wantBuilds; sizes[sharedPool] != wantShared || sizes[livePool] != wantLive || sizes[indexBuildsPool] != wantBuilds {
					t.Errorf("shared pool %d, live pages' pool %d and background index builds' pool %d, want %d, %d and %d",
						sizes[sharedPool], sizes[livePool], sizes[indexBuildsPool], wantShared, wantLive, wantBuilds)
				}
				if got, want := ConnectionsFor(set, tc.sizes), ConnectionsFor(set, PoolSizes{})-sharedPoolSize+tc.setting; got != want {
					t.Errorf("ConnectionsFor = %d, want the %d a shared pool of %d alone opened", got, want, tc.setting)
				}
			})
		}
	}
	if got := ConnectionsFor(rolestest.Of(roles.Worker), PoolSizes{Shared: new(20)}); got != 113 {
		t.Errorf("a worker process with DISPATCH_POOL_SIZE_SHARED=20 opens %d connections, want 113", got)
	}
}

// Each configurable pool of a store of every role opens at the size its setting gives, and the
// shared pool at its setting less the live pages' pool (LivePoolSize) and the background index
// builds' (IndexBuildConnections). The control is a shared pool opened at its setting.
func TestEachPoolOpensAtTheSizeItsSettingGives(t *testing.T) {
	t.Parallel()
	sizes := PoolSizes{
		Shared: new(20), Rooms: new(2), RoomAppends: new(3), Compaction: new(3),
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
				want -= LivePoolSize + IndexBuildConnections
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
	request, err := openRequestPoolAtItsShare(t.Context(), p)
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
	if err := errors.Join(p.OpenRelay(), p.OpenLive()); err != nil {
		t.Fatal(err)
	}
	registry, err := p.RegistryConfig()
	if err != nil {
		t.Fatal(err)
	}
	configs := map[string]*pgxpool.Config{"request": request.pool.Config(), "relay": p.relay.Load().Config(), "live": p.live.Load().Config(), "registry": registry}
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
	api, rooms, worker := rolestest.Of(roles.API), rolestest.Of(roles.Rooms), rolestest.Of(roles.Worker)
	for _, set := range []roles.Set{api, rooms, worker, api | rooms, api | worker, rooms | worker, roles.All} {
		byDefault, smallest := int32(40), 13
		switch set {
		case worker:
			byDefault, smallest = 42, 11
		case api | worker, rooms | worker, roles.All:
			byDefault, smallest = 34, 19
		}
		for _, tc := range []struct {
			name  string
			sizes PoolSizes
			want  int32
		}{
			{"default", PoolSizes{}, byDefault},
			{"smallest", PoolSizes{Shared: new(smallest)}, 5},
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

// TestAServersTwoPoolsHoldTheSharedPoolTogether opens what a server opens: its own pool with its part
// alone, and the request pool beside it.
func TestAServersTwoPoolsHoldTheSharedPoolTogether(t *testing.T) {
	t.Parallel()
	dsn := openTestStore(t).Pool.Config().ConnConfig.ConnString()
	api, rooms, worker := rolestest.Of(roles.API), rolestest.Of(roles.Rooms), rolestest.Of(roles.Worker)
	for _, tc := range []struct {
		name            string
		set             roles.Set
		sizes           PoolSizes
		request, system int32
	}{
		{"default", roles.All, PoolSizes{}, 4, 30},
		{"default", api, PoolSizes{}, 4, 36},
		{"default", rooms, PoolSizes{}, 4, 36},
		{"default", worker, PoolSizes{}, 2, 40},
		{"smallest", roles.All, PoolSizes{Shared: new(19)}, 2, 3},
		{"smallest", api, PoolSizes{Shared: new(13)}, 2, 3},
		{"smallest", rooms, PoolSizes{Shared: new(13)}, 2, 3},
		{"smallest", worker, PoolSizes{Shared: new(11)}, 2, 3},
	} {
		t.Run(tc.set.String()+"/"+tc.name, func(t *testing.T) {
			server := openRolePoolStore(t, dsn, WithRoles(tc.set), WithPoolSizes(tc.sizes), WithSystemPart())
			requests, err := OpenRequestStore(t.Context(), server)
			if err != nil {
				t.Fatal(err)
			}
			request, system := requests.Pool.Config().MaxConns, server.Pool.Config().MaxConns
			if request != tc.request || system != tc.system {
				t.Errorf("%d connections for requests and %d for the server's own work, want %d and %d", request, system, tc.request, tc.system)
			}
			if whole := tc.sizes.effective(tc.set)[sharedPool]; int(request+system) != whole {
				t.Errorf("the two pools hold %d connections together, want the shared pool's %d", request+system, whole)
			}
		})
	}
}

func TestTheSharedPoolIsDividedByWhatAProcessServes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		set                     roles.Set
		shared, request, system int
	}{
		{roles.All, 48, 4, 30},
		{rolestest.Of(roles.API, roles.Rooms), 48, 4, 36},
		{rolestest.Of(roles.Rooms), 48, 4, 36},
		{rolestest.Of(roles.API, roles.Rooms), 15, 4, 3},
		{rolestest.Of(roles.API, roles.Rooms), 14, 3, 3},
		{rolestest.Of(roles.API, roles.Rooms), 13, 2, 3},
		{rolestest.Of(roles.API, roles.Worker), 102, 4, 84},
		{roles.All, 21, 4, 3},
		{roles.All, 19, 2, 3},
		{rolestest.Of(roles.Worker), 48, 2, 40},
		{rolestest.Of(roles.Worker), 12, 2, 4},
		{rolestest.Of(roles.Worker), 11, 2, 3},
	} {
		if request, system := SharedPartsFor(tc.set, PoolSizes{Shared: new(tc.shared)}); request != tc.request || system != tc.system {
			t.Errorf("%s with a shared pool of %d: %d for requests and %d for the server's own work, want %d and %d",
				tc.set, tc.shared, request, system, tc.request, tc.system)
		}
	}
}

func TestAPoolSizeBelowItsFloorOrForAPoolTheRolesDoNotOpenIsRefused(t *testing.T) {
	t.Parallel()
	beside := func(words ...string) []string { return append(words, "or more", "unset it") }
	for _, tc := range []struct {
		kind  poolKind
		set   roles.Set
		floor int
		words []string
	}{
		{sharedPool, roles.All, 19, beside("the 8 of its live pages and the 6 of its background index builds", "raise it to 19")},
		{sharedPool, rolestest.Of(roles.Worker), 11, beside("takes the 6 of its background index builds out", "raise it to 11")},
		{sharedPool, rolestest.Of(roles.API), 13, beside("takes the 8 of its live pages out", "raise it to 13")},
		{sharedPool, rolestest.Of(roles.Rooms), 13, beside("takes the 8 of its live pages out", "raise it to 13")},
		{roomsPool, roles.All, 1, nil},
		{roomAppendsPool, roles.All, 1, nil},
		{compactionPool, roles.All, 1, nil},
		{horizonPool, roles.All, 1, nil},
		{outboxPool, roles.All, 2, nil},
		{textTreesPool, roles.All, 1, nil},
		{leasesPool, roles.All, LeaseCallersFor(roles.All), nil},
		{leasesPool, rolestest.Of(roles.Worker), LeaseCallersFor(rolestest.Of(roles.Worker)), nil},
		{leasesPool, rolestest.Of(roles.API), LeaseCallersFor(rolestest.Of(roles.API)), nil},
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
		{outboxPool, rolestest.Of(roles.API)},
		{horizonPool, rolestest.Of(roles.Rooms)},
		{leasesPool, rolestest.Of(roles.API)},
		{leasesPool, rolestest.Of(roles.API, roles.Rooms)},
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
	worker := rolestest.Of(roles.Worker)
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
	if err := workerPool.UseLeaseCallers(NewLeaseCallers(rolestest.Of(roles.Rooms))); err == nil {
		t.Fatal("a worker pool accepted a rooms registry")
	}
	if _, err := workerPool.TextTrees(); err != nil {
		t.Fatal(err)
	}
	if _, err := workerPool.Outbox(); err != nil {
		t.Fatal(err)
	}
	openTestPool(t, func() (*pgxpool.Pool, error) { return separateTestPgx(workerPool.Rooms) })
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
	for _, set := range []roles.Set{rolestest.Of(roles.API), rolestest.Of(roles.Rooms), rolestest.Of(roles.API, roles.Rooms)} {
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
	api := rolestest.Of(roles.API)
	apiPool := openRolePoolStore(t, dsn, WithRoles(api)).Pool
	_, err = apiPool.TextTrees()
	checkOutsideRoles(t, err, "display tree fill", api)
	_, err = apiPool.Outbox()
	checkOutsideRoles(t, err, "outbox", api)
	_, err = apiPool.IndexBuilds()
	checkOutsideRoles(t, err, "background index builds", api)
	checkListenerOutsideRoles(t, apiPool, OutboxListenerApplicationName, "listener: outbox LISTEN", api)
	openTestPool(t, func() (*pgxpool.Pool, error) { return separateTestPgx(apiPool.Rooms) })
	openTestPool(t, apiPool.Horizon)

	rooms := rolestest.Of(roles.Rooms)
	roomsPool := openRolePoolStore(t, dsn, WithRoles(rooms)).Pool
	_, err = roomsPool.Horizon()
	checkOutsideRoles(t, err, "event horizon", rooms)
	openTestPool(t, roomsPool.EventWakes)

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
	for _, row := range []struct {
		name, base string
		identity   uuid.UUID
	}{
		{name: "bare"},
		{name: "prefixed", base: "x"},
		{name: "of a server process", base: "a-büro-deployment", identity: uuid.New()},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := row.base
			q := dsn.Query()
			q.Del("application_name")
			q.Set("pool_min_conns", "2")
			q.Set("pool_min_idle_conns", "2")
			if base != "" {
				q.Set("application_name", base)
			}
			configured := *dsn
			configured.RawQuery = q.Encode()
			p := openRolePoolStore(t, configured.String(), WithIdentity(row.identity)).Pool
			prefixed := func(name string) string {
				if base != "" {
					name = base + "/" + name
				}
				return SessionName(name, row.identity)
			}
			for _, pc := range roleTestPools(p) {
				want := SessionName(base, row.identity)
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
			request, err := openRequestPool(t.Context(), p, keepingRole, 1)
			if err != nil {
				t.Fatalf("open the request pool: %v", err)
			}
			if got, want := request.SessionName("a step"), SessionName("a step", row.identity); got != want {
				t.Errorf("a request pool names a step's session %q, want %q", got, want)
			}
			for _, listener := range []struct {
				name string
				want string
			}{
				{OutboxListenerApplicationName, prefixed("dispatch-outbox-listen")},
				{"dispatch-listener test", SessionName("dispatch-listener test", row.identity)},
				{"custom test", SessionName("custom test", row.identity)},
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

func TestASessionNameEndsWithTheWholeIdentity(t *testing.T) {
	t.Parallel()
	const id = "0b9f6a1c-2d3e-4f50-8a61-7b8c9d0e1f23"
	for _, row := range []struct{ name, want string }{
		{"", id},
		{"dispatch-health", "dispatch-health " + id},
		{"büro/dispatch-health", "b??ro/dispatch-health " + id},
		{"dispatch-listener " + id, "dispatch-listener " + id},
		{"a-long-deployment-name/dispatch-rooms", "oyment-name/dispatch-rooms " + id},
	} {
		if got := SessionName(row.name, uuid.MustParse(id)); got != row.want {
			t.Errorf("SessionName(%q) = %q, want %q", row.name, got, row.want)
		}
		if got := SessionName(row.name, uuid.Nil); got != row.name {
			t.Errorf("SessionName(%q) with no identity = %q, want the name as it is", row.name, got)
		}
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

func separateTestPgx(open func() (SeparatePool, error)) (*pgxpool.Pool, error) {
	separate, err := open()
	return separate.pool, err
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
		{roomsPool, "dispatch-rooms", func() (*pgxpool.Pool, error) { return separateTestPgx(p.Rooms) }},
		{documentChecksPool, "dispatch-document-checks", func() (*pgxpool.Pool, error) { return separateTestPgx(p.DocumentChecks) }},
		{roomAppendsPool, "dispatch-room-appends", p.RoomAppends},
		{compactionPool, "dispatch-compaction", func() (*pgxpool.Pool, error) { return separateTestPgx(p.Compaction) }},
		{horizonPool, "dispatch-horizon", p.Horizon},
		{eventWakesPool, "dispatch-event-wakes", p.EventWakes},
		{livePool, liveApplicationName, p.LivePoolForTest},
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

// Reserved is the names that have reserved a connection, in the order they took it.
func (c *LeaseCallers) Reserved() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reserved)
}

func (p *LeasePool) Stat() *pgxpool.Stat {
	pool, err := p.Pool()
	if err != nil {
		return nil
	}
	return pool.Stat()
}

func (p *RawLeasePool) Stat() *pgxpool.Stat {
	return p.leases.Stat()
}
