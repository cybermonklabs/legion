package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// export_test.go lends the external test package store_test the parts of this package's tests
// its rows read. store_test holds the tests that import packages which import this one, such as
// api and benchtime, and so cannot be tests of this package.

// The helpers this package's own tests migrate a database with.
var (
	OpenEmptyTestStore = openEmptyTestStore
	MigrateThrough     = migrateThrough
)

const HealthApplicationName = healthApplicationName
const HealthRetirementAllowance = healthRetirementAllowance

// SearchItemKindsForTest is the kind of each search item source, the kinds Go writes to search_items.
func SearchItemKindsForTest() []string {
	kinds := make([]string, len(searchItemSources))
	for i, source := range searchItemSources {
		kinds[i] = source.kind
	}
	return kinds
}

// GitHubTokenInSealedFormForTest reports whether value is in the sealed form a stored GitHub token
// takes, the one githubTokenSeal.open reads (sealedGitHubTokenBody).
func GitHubTokenInSealedFormForTest(value string) bool {
	_, ok := sealedGitHubTokenBody(value)
	return ok
}

// OpenFleetStore is openFleetStore for store_test: a database of its own, migrated and seeded
// with the owners of fleetOwners, and the first of its two issues, whose owner lock a row holds
// to hold the owner lock gate shared.
func OpenFleetStore(t *testing.T) (*Store, Owner) {
	t.Helper()
	s, owners := openFleetStore(t)
	return s, owners.issueA
}

// ArriveAsAnEarlierBuildsRegistration runs an earlier build's registration (earlierBuildArrivals)
// for instance in a transaction of its own on conn, its lock waits bounded by the moment the
// shared wait gives up (setFleetLockTimeout), and commits it (arriveOn).
func ArriveAsAnEarlierBuildsRegistration(ctx context.Context, t *testing.T, conn *pgxpool.Conn, instance string) error {
	return arriveOn(ctx, t, conn, earlierBuildArrivals[1], instance)
}

// RegistrationGateBound is registrationGateBound: owner_lock_legacy_registration's lock_timeout,
// the most an earlier build's registration waits for the owner lock gate.
const RegistrationGateBound = registrationGateBound
