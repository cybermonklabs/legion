package mergewindow_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

// TestMain runs the harness's tests, each on a database of its own (storetest.Open), four at once
// (storetest.DefaultParallel).
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// These acceptance tests need a database in CI, where a skip would count as a pass.
func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s to run this acceptance test", storetest.DatabaseURLEnv)
	}
}
