package pgmigrate

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestMain takes the binary's slots of the test connection budget of the server
// DISPATCH_TEST_DATABASE_URL names (testdb.MainSlots), then runs the package's tests. This package
// makes its databases with testdb and testpg, not with storetest's Run, which takes the slots for
// the Dispatch packages that run it. Where the take fails it exits 1 and runs no test; with the
// variable unset it takes nothing, and testpg.URL starts a server of the test's own.
func TestMain(m *testing.M) {
	if _, ok := testdb.MainSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), 0, 0); !ok {
		os.Exit(1)
	}
	os.Exit(m.Run())
}
