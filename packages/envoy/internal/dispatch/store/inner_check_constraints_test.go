package store_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheCheckRowsAgreeWithTheirGoCode(t *testing.T) {
	t.Parallel()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	for _, column := range []string{"access_token", "refresh_token"} {
		name := "github_connections_" + column + "_check"
		t.Run(name, func(t *testing.T) {
			rows := append([]storetest.CheckRow{{Name: "NULL", Values: map[string]any{column: nil}, Go: true}},
				storetest.StringCheckRows(column, store.GitHubTokenInSealedFormForTest, "gh1:", "gh1:AAAA", "gh2:AAAA", "GH1:AAAA", "", "token")...)
			storetest.HoldCheckRows(t, db, name, rows)
		})
	}
}
