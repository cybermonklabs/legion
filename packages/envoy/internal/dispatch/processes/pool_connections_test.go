package processes

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// poolStates is pool's series of store.PoolConnectionsMetric off registry's exposition text, by
// state, nil where the pool has none.
func poolStates(t *testing.T, registry *metrics.Registry, pool string) map[string]int64 {
	t.Helper()
	var states map[string]int64
	prefix := store.PoolConnectionsMetric + `{pool="` + pool + `",state="`
	for line := range strings.SplitSeq(string(registry.Text(store.PoolConnectionsMetric)), "\n") {
		labels, found := strings.CutPrefix(line, prefix)
		if !found {
			continue
		}
		state, value, _ := strings.Cut(labels, `"} `)
		read, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the value of %q: %v", line, err)
		}
		if states == nil {
			states = map[string]int64{}
		}
		states[state] = read
	}
	return states
}

// The pool Register opens for the registry's statements is counted among the store's pools
// (store.Pool.Track) under store.RegistryPoolName from the registration to its Deregister, with
// its size as max: none before a process registers, and none once it has deregistered, whose
// pool is closed.
func TestPoolConnectionGaugesFollowEachPool(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registry := metrics.New()
	database.Pool.ObserveConnections(registry)
	if states := poolStates(t, registry, store.RegistryPoolName); states != nil {
		t.Fatalf("before any process registered the %s pool reads %v, want no series", store.RegistryPoolName, states)
	}
	registration := mustRegister(t, database, "c1", "K0")
	states := poolStates(t, registry, store.RegistryPoolName)
	if states == nil || states["max"] != int64(store.RegistryPoolSize()) {
		t.Fatalf("while the process is registered the %s pool reads %v, want a series with max %d", store.RegistryPoolName, states, store.RegistryPoolSize())
	}
	for _, state := range []string{"acquired", "idle", "constructing"} {
		if _, ok := states[state]; !ok {
			t.Errorf("the %s pool has no %s series", store.RegistryPoolName, state)
		}
	}
	if err := registration.Deregister(context.Background()); err != nil {
		t.Fatalf("deregister: %v", err)
	}
	if states := poolStates(t, registry, store.RegistryPoolName); states != nil {
		t.Fatalf("once the process deregistered the %s pool reads %v, want no series", store.RegistryPoolName, states)
	}
}
