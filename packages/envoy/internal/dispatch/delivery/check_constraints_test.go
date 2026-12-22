package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The stored claim key is what dispatchClaimKey returns for a body's standalone Dispatch line, or
// "" for none: merge_bot_pull_request_claims_body_issue_key_check holds the same 21-byte bound
// (a project key is at most ten bytes and an issue number a PostgreSQL integer).
func TestTheCheckRowsAgreeWithDispatchClaimKey(t *testing.T) {
	t.Parallel()
	storetest.HoldCheckRows(t, storetest.Open(t), "merge_bot_pull_request_claims_body_issue_key_check",
		storetest.StringCheckRows("body_issue_key", func(key string) bool { return key == "" || dispatchClaimKey("Dispatch: "+key) == key },
			"", "ACME-1", "ABCDEFGHIJ-2147483647", "ABCDEFGHIJ-21474836470"))
}
