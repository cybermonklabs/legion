package advisorystore_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/functionlist"
)

func init() { advisorystore.Migrations = store.Migrations() }

func TestTheStoresIndexBuildKeysHaveTheirRows(t *testing.T) {
	t.Parallel()
	for _, key := range []struct {
		name            string
		store, registry int64
	}{
		{"the owed index build", store.OwedIndexLockKey, advisorystore.OwedIndexLockKey},
		{"the search index build", store.SearchIndexLockKey, advisorystore.SearchIndexLockKey},
		{"the index retirement", store.IndexRetirementLockKey, advisorystore.IndexRetirementKey},
	} {
		if key.store != key.registry {
			t.Errorf("%s takes %#x, and its row states %#x", key.name, key.store, key.registry)
		}
	}
}

// TestSQLFunctionsNamesEveryFunctionThatTakesAnAdvisoryLock holds advisorystore.SQLFunctions to
// store's migrations: each SQL function that they leave defined and whose own body takes or tries
// an advisory lock has an entry, and each entry is such a function.
func TestSQLFunctionsNamesEveryFunctionThatTakesAnAdvisoryLock(t *testing.T) {
	t.Parallel()
	lockers, err := functionlist.AdvisoryLockers(store.Migrations(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(lockers) == 0 {
		t.Fatal("the migrations leave no function that takes an advisory lock")
	}
	for _, name := range lockers {
		if _, ok := advisorystore.SQLFunctions[name]; !ok {
			t.Errorf("%s takes an advisory lock in a live migration, and SQLFunctions does not name it", name)
		}
	}
	for name := range advisorystore.SQLFunctions {
		if !slices.Contains(lockers, name) {
			t.Errorf("SQLFunctions names %s, which no live migration defines taking an advisory lock", name)
		}
	}
}
