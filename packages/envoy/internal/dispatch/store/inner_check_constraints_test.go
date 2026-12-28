package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/checkwords"
)

func TestEveryEnumerationCheckMatchesItsGoSet(t *testing.T) {
	t.Parallel()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	const id = "search_items.search_items_kind_check"
	t.Run(id, func(t *testing.T) {
		checkwords.Hold(t, db.Pool, id, checkwords.Words{Go: store.SearchItemKindsForTest()})
	})
}
