package delivery

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestTheCheckRowsAgreeWithDispatchClaimKey(t *testing.T) {
	t.Parallel()
	storetest.HoldCheckRows(t, storetest.Open(t), "merge_bot_pull_request_claims_body_issue_key_check",
		storetest.StringCheckRows("body_issue_key", func(key string) bool { return key == "" || dispatchClaimKey("Dispatch: "+key) == key },
			"", "ACME-1", "ABCDEFGHIJ-2147483647", "ABCDEFGHIJ-21474836470"))
}
