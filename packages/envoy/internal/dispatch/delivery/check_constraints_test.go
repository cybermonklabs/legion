package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestTheCheckRowsAgreeWithDispatchClaimKey(t *testing.T) {
	t.Parallel()
	storetest.HoldCheckRows(t, storetest.Open(t), "pull_request_heads_named_issue_key_check",
		storetest.StringCheckRows("named_issue_key", func(key string) bool { return key == "" || dispatchClaimKey("Dispatch: "+key) == key },
			"", "ACME-1", "ABCDEFGHIJ-2147483647", "ABCDEFGHIJ-21474836470"))
}
