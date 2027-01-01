package advisorystore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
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
