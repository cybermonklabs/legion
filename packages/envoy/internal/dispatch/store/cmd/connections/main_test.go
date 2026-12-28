package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The JSON output is the store's own table and demand, which infra/gcp's pool tests hold their
// copy to: a query's connections are store.ConnectionsFor at the sizes it sets, and a size set
// by no pool is refused rather than dropped.
func TestTheJSONOutputIsTheStoresTableAndDemand(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	in := `[{"roles": "worker"}, {"roles": "worker", "sizes": {"DISPATCH_POOL_SIZE_SHARED": 16, "DISPATCH_POOL_SIZE_LEASES": 50}}, {"roles": "api,rooms"}]`
	if err := writePools(strings.NewReader(in), &out); err != nil {
		t.Fatalf("writePools: %v", err)
	}
	var got answer
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("the output %q is not the answer's JSON: %v", out.String(), err)
	}
	worker, apiRooms := roles.Set(roles.Worker), roles.Set(roles.API|roles.Rooms)
	shared, leases := 16, 50
	want := []int{
		store.ConnectionsFor(worker, store.PoolSizes{}),
		store.ConnectionsFor(worker, store.PoolSizes{Shared: &shared, Leases: &leases}),
		store.ConnectionsFor(apiRooms, store.PoolSizes{}),
	}
	if len(got.Connections) != len(want) {
		t.Fatalf("connections %v, want %v", got.Connections, want)
	}
	for i := range want {
		if got.Connections[i] != want[i] {
			t.Errorf("query %d: connections %d, want %d", i, got.Connections[i], want[i])
		}
	}
	if got.Connections[0] == got.Connections[1] {
		t.Errorf("the sizes a query sets change nothing: %v", got.Connections)
	}
	if got.ConnectionsPerProcess != store.ConnectionsPerProcess {
		t.Errorf("connectionsPerProcess %d, want %d", got.ConnectionsPerProcess, store.ConnectionsPerProcess)
	}
	if got.LeaseCallers["api,worker"] != store.LeaseCallersFor(roles.Set(roles.API|roles.Worker)) {
		t.Errorf("leaseCallers %v", got.LeaseCallers)
	}
	table := store.PoolTable()
	if len(got.Pools) != len(table) {
		t.Fatalf("%d pools, want the table's %d", len(got.Pools), len(table))
	}
	for i, row := range table {
		p := got.Pools[i]
		if p.Name != row.Name || p.Roles != row.Roles.String() || p.Configurable != row.Configurable ||
			p.Setting != row.Setting || p.Default != row.Default || p.Floor != row.Floor || p.Defaults["worker"] != row.DefaultFor(worker) {
			t.Errorf("pool %d is %+v, want the table's %+v", i, p, row)
		}
	}

	err := writePools(strings.NewReader(`[{"roles": "worker", "sizes": {"DISPATCH_POOL_SIZE_NONE": 1}}]`), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), `no pool is set by "DISPATCH_POOL_SIZE_NONE"`) {
		t.Errorf("a size no pool sets: %v, want a refusal naming it", err)
	}
}
