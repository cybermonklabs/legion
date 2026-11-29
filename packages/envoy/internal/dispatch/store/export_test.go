package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// export_test.go lends the external test package store_test the parts of this package's tests
// its rows read. A row of benchtime's timing lane over a scene of this package's lives in
// store_test because benchtime imports this package, so this package's own tests cannot import
// benchtime; store_test can, and reaches the scene's helpers here.

// OpenFleetStore is openFleetStore for store_test: a database of its own, migrated and seeded
// with the owners of fleetOwners, and the first of its two issues, whose owner lock a row holds
// to hold the owner lock gate shared.
func OpenFleetStore(t *testing.T) (*Store, Owner) {
	t.Helper()
	s, owners := openFleetStore(t)
	return s, owners.issueA
}

// ArriveAsAnEarlierBuildsRegistration runs an earlier build's registration (earlierBuildArrivals)
// for instance in a transaction of its own on conn, its lock waits bounded by the test binary's
// deadline, and commits it (arriveOn).
func ArriveAsAnEarlierBuildsRegistration(ctx context.Context, t *testing.T, conn *pgxpool.Conn, instance string) error {
	return arriveOn(ctx, t, conn, earlierBuildArrivals[1], instance)
}

// RegistrationGateBound is registrationGateBound: owner_lock_legacy_registration's lock_timeout,
// the most an earlier build's registration waits for the owner lock gate.
const RegistrationGateBound = registrationGateBound
