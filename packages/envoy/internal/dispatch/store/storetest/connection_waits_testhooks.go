//go:build testhooks

package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// BoundingWaits is tracer together with the store's own timer of a request, whose waits for a
// connection then have a bound as on the stores that Open gives. Traced puts a tracer in the place of
// the store's own, so with tracer alone no wait has a bound and connwait.RefuseWait refuses none.
func BoundingWaits(tracer pgx.QueryTracer) pgx.QueryTracer {
	return store.RequestTimerForTest(tracesCallersStatement(tracer), connectionWaits)
}

// HoldRequestConnections holds every connection of pool that a request can use: those of the shared pool,
// of each request pool beside it and of the requests' safe horizon. The live pages' pool stays free.
func HoldRequestConnections(t testing.TB, pool *store.Pool) (release func()) {
	t.Helper()
	horizon, err := pool.Horizon()
	if err != nil {
		t.Fatalf("open the pool of the requests' safe horizon: %v", err)
	}
	held := []func(){HoldConnections(t, pool, 0), HoldConnections(t, horizon, 0)}
	for _, request := range pool.RequestPoolsForTest() {
		held = append(held, HoldConnections(t, request, 0))
	}
	return func() {
		for _, release := range held {
			release()
		}
	}
}
