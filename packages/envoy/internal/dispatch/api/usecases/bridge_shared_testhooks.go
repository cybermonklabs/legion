//go:build testhooks

package usecases

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var KeyedMethodForTest = KeyedMethod

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CallerHeaderValueForTest = callerHeaderValue

var DocumentRowOfForTest = documentRowOf

var GoingStepsForTest = goingSteps

const MaintenanceLeaseForTest = maintenanceLease

var MaintenancePassForTest = maintenancePass

var MustV2DecoderForTest = MustV2Decoder

var RunMaintenanceSweepOnForTest = runMaintenanceSweepOn

// SpecHeadsPassForTest is the spec query heads' pass of the maintenance sweep of a process that
// serves commit, run every interval at the times now reads.
func SpecHeadsPassForTest(pool *store.Pool, commit string, interval time.Duration, now func() time.Time) func(context.Context) {
	return (&specHeadsPass{pool: pool, commit: commit, interval: interval, now: now}).run
}

var KeptNamesReadableQueryForTest = keptNamesReadableQuery

var KeptPlacesOfForTest = keptPlacesOf

var UndecodableRoutesForTest = UndecodableRoutes

var WithStepActorForTest = withStepActor
