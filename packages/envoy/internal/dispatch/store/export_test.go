package store

import (
	"testing"
	"testing/fstest"
)

// The helpers this package's own tests migrate a database and count its census with, for its
// external tests (package store_test), which import packages that import this one - storetest,
// graphstore, and reporename, whose rename pass rewrites what a migration wrote - and so cannot be
// tests of this package.
var (
	OpenEmptyTestStore = openEmptyTestStore
	MigrateThrough     = migrateThrough
)

// OpenMigratedTestStore is openMigratedTestStore, for the external tests.
func OpenMigratedTestStore(t *testing.T, version int) *Store {
	return openMigratedTestStore(t, version)
}

// MigrationsThrough is migrationsThrough, for the external tests.
func MigrationsThrough(t *testing.T, version int) fstest.MapFS { return migrationsThrough(t, version) }

// CensusCount is censusCount, for the external tests.
func CensusCount(t *testing.T, store *Store, version int) int64 {
	return censusCount(t, store, version)
}
