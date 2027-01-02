//go:build testhooks

package storetest

import (
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// BoundingWaits is tracer together with the store's own timer of a request, whose waits for a
// connection then have a bound as on the stores that Open gives. Traced puts a tracer in the place of
// the store's own, so with tracer alone no wait has a bound and connwait.RefuseWait refuses none.
func BoundingWaits(tracer pgx.QueryTracer) pgx.QueryTracer {
	return store.RequestTimerForTest(tracesCallersStatement(tracer), connectionWaits)
}
