package store

import "testing"

// OpenMigratedForTest is openMigratedTestStore at the latest migration, for this package's
// external tests (package store_test): a test that imports a package which imports store
// (graphcensus) cannot be one of its internal tests.
func OpenMigratedForTest(t *testing.T) *Store { return openMigratedTestStore(t, latestVersion) }
