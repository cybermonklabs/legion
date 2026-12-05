package storetest

import (
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// A test binary that imports this fixture records each advisory-lock take that its traced
// connections are granted when DISPATCH_LOCK_ORDER_RECORD names a directory, as CI's
// dispatch-lock-order job sets it (.github/scripts/dispatch-lock-order.sh). The variable is the
// fixture's, as DISPATCH_TEST_DATABASE_URL is: the server reads its environment only through its
// settings table, so the registry is handed the directory rather than reading it.
func init() {
	advisorystore.RecordTo(os.Getenv(advisorystore.RecordEnv))
}
