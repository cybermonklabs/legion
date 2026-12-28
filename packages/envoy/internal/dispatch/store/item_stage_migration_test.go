package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheItemClaimsMigrationHoldsWhatItsSourcesRender: the up file is delivery's item claims and then the registry's
// item stage, and the down file takes them back in the other order.
func TestTheItemClaimsMigrationHoldsWhatItsSourcesRender(t *testing.T) {
	const path = "migrations/20261226234600_pull_request_item_claims"
	up, down, err := store.RowSecurityRepositoryItemsSQL()
	if err != nil {
		t.Fatal(err)
	}
	store.MatchContentMigration(t, path+".up.sql", delivery.ItemClaimSQL()+up)
	store.MatchContentMigration(t, path+".down.sql", down+delivery.ItemClaimDownSQL())
}
