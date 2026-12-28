package store

import (
	"strings"
	"testing"
)

// TestTheItemStagesMigrationHoldsWhatTheRegistryRenders: the statements of the item stage end the up file and begin the
// down file, around the tables and functions of delivery.ItemClaimSQL and delivery.ItemClaimDownSQL.
func TestTheItemStagesMigrationHoldsWhatTheRegistryRenders(t *testing.T) {
	const (
		path        = "migrations/20261226234600_pull_request_item_claims"
		firstColumn = `alter table "public"."pull_request_item_heads" add column`
		claimsDown  = "set local lock_timeout = '500ms';\n"
	)
	up, down, err := RowSecurityRepositoryItemsSQL()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(up, firstColumn) {
		t.Fatalf("the item stage begins with %.80q, want the columns of its first table", up)
	}
	claims, _, found := strings.Cut(heldMigration(t, path+".up.sql"), firstColumn)
	if !found {
		t.Fatalf("%s.up.sql has no statement of the item stage", path)
	}
	matchContentMigration(t, path+".up.sql", claims+up)
	_, reverse, found := strings.Cut(heldMigration(t, path+".down.sql"), claimsDown)
	if !found {
		t.Fatalf("%s.down.sql does not end with the item claims' own reverse", path)
	}
	matchContentMigration(t, path+".down.sql", down+claimsDown+reverse)
}
