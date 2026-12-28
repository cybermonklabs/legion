package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/checkwords"
)

func TestEveryEnumerationCheckMatchesItsGoSet(t *testing.T) {
	t.Parallel()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	const id = "search_items.search_items_kind_check"
	t.Run(id, func(t *testing.T) {
		writtenByABaseBuild := []string{"message"}
		checkwords.Hold(t, db.Pool, id, checkwords.Words{Go: store.SearchItemKindsForTest(), Reserved: writtenByABaseBuild})
	})
}

func TestEveryPredicateCheckAgreesWithItsGoCode(t *testing.T) {
	t.Parallel()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	for _, column := range []string{"access_token", "refresh_token"} {
		name := "github_connections_" + column + "_check"
		t.Run("github_connections."+name, func(t *testing.T) {
			rows := append([]storetest.CheckRow{{Name: "NULL", Values: map[string]any{column: nil}, Go: true}},
				storetest.StringCheckRows(column, store.GitHubTokenInSealedFormForTest, "gh1:", "gh1:AAAA", "gh2:AAAA", "GH1:AAAA", "", "token")...)
			storetest.HoldCheckRows(t, db, name, rows)
		})
	}
}
