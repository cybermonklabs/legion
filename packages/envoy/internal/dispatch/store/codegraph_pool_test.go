package store

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

func TestCodegraphSchedulerOpensItsOwnDatabasePool(t *testing.T) {
	t.Parallel()

	role := roles.Of(roles.CodegraphBases)
	dsn := testDatabaseURL(t)
	open := func(t *testing.T, sizes PoolSizes) (*Store, *LeasePool) {
		t.Helper()
		callers := NewLeaseCallers(role)
		lease, err := callers.For("scheduler")
		if err != nil {
			t.Fatal(err)
		}
		if err := callers.Complete([]string{"scheduler"}); err != nil {
			t.Fatal(err)
		}
		return openRolePoolStore(t, dsn, WithRoles(role), WithLeaseCallers(callers), WithPoolSizes(sizes)), lease
	}
	database, lease := open(t, PoolSizes{})

	var application string
	if err := database.Pool.QueryRow(t.Context(), "select current_setting('application_name')").Scan(&application); err != nil {
		t.Fatal(err)
	}
	if application != "dispatch-codegraph-bases" {
		t.Fatalf("scheduler statement ran as %q", application)
	}
	held, err := lease.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	held.Release()
	if _, err := database.Pool.Rooms(); err == nil {
		t.Fatal("scheduler opened the document rooms pool")
	}
	if _, err := database.Pool.RegistryConfig(); err == nil {
		t.Fatal("scheduler opened the registry pool")
	}

	// The listener is the role's LISTEN on its due notification (codegraphsched.DueChannel), one
	// connection of its own.
	const total, delta, listener = 6, 5, 1
	primary := int(database.Pool.pool.Stat().MaxConns())
	leases := int(lease.Stat().MaxConns())
	health := int(openTestPool(t, database.Pool.healthPool).Stat().MaxConns())
	if got := primary + leases + health + healthRetirementAllowance + listener; got != total {
		t.Errorf("scheduler budgets %d connections (%d query, %d lease, %d health, %d retiring health and %d listener), want %d",
			got, primary, leases, health, healthRetirementAllowance, listener, total)
	}
	defaults := DefaultPoolSizes(role)
	if !reflect.DeepEqual(defaults, PoolSizes{CodegraphBases: &primary, Leases: &leases}) {
		t.Errorf("scheduler defaults must include only the opened query and lease pools at %d and %d connections", primary, leases)
	}
	for _, sizes := range []PoolSizes{{}, defaults} {
		if got := ConnectionsFor(role, sizes); got != total {
			t.Errorf("ConnectionsFor = %d, want %d", got, total)
		}
	}
	for _, tc := range []struct {
		name   string
		sizes  PoolSizes
		query  int
		leases int
	}{
		{"query pool override", PoolSizes{CodegraphBases: new(primary + delta)}, primary + delta, leases},
		{"lease pool override", PoolSizes{Leases: new(leases + delta)}, primary, leases + delta},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, lease := open(t, tc.sizes)
			if got := int(database.Pool.pool.Stat().MaxConns()); got != tc.query {
				t.Errorf("scheduler query pool MaxConns = %d, want %d", got, tc.query)
			}
			if got := int(openTestPool(t, lease.Pool).Stat().MaxConns()); got != tc.leases {
				t.Errorf("scheduler lease pool MaxConns = %d, want %d", got, tc.leases)
			}
			if got := ConnectionsFor(role, tc.sizes); got != total+delta {
				t.Errorf("ConnectionsFor = %d, want %d", got, total+delta)
			}
		})
	}
	for _, kind := range []poolKind{sharedPool, roomsPool, roomAppendsPool, compactionPool, horizonPool, outboxPool, textTreesPool} {
		row := poolTable[kind]
		var override PoolSizes
		*override.field(kind) = new(row.Default + delta)
		if got := ConnectionsFor(role, override); got != total {
			t.Errorf("ConnectionsFor with an override for %s = %d, want %d", row.Name, got, total)
		}
		opened, err := Open(t.Context(), dsn, WithRoles(role), WithPoolSizes(override))
		if opened != nil {
			opened.Pool.Close()
		}
		checkOutsideRoles(t, err, row.Name, role)
	}

	for _, set := range []roles.Set{roles.Of(roles.API), roles.Of(roles.Worker)} {
		opened, err := Open(t.Context(), dsn, WithRoles(set), WithPoolSizes(PoolSizes{CodegraphBases: new(primary + delta)}))
		if opened != nil {
			opened.Pool.Close()
		}
		checkOutsideRoles(t, err, "codegraph bases", set)
	}
}
