package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const formerCommit, pushedCommit = "0987654321098765432109876543210987654321", "1234567890123456789012345678901234567890"

func committing(sql string, _ []any) bool { return sql == "commit" }

func emptyStoredKeys(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const claims = " set item_claim_issue_keys = null, item_claims_unread = null, item_own_claimed = null, item_words_unread = null; "
	for table, write := range map[string]string{
		"pull_request_heads": "update pull_request_heads" + claims, "delivery_pull_requests": "update delivery_pull_requests" + claims,
		"pull_request_items": "delete from pull_request_items; ", "pull_request_item_heads": "delete from pull_request_item_heads; ",
	} {
		if _, err := pool.Exec(ctx, "alter table "+table+" disable trigger user; "+write+"alter table "+table+" enable trigger user"); err != nil {
			t.Fatalf("empty the stored claims: %v", err)
		}
	}
}
