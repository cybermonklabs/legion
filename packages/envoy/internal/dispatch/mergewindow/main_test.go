package mergewindow_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestMain runs the harness's tests, each on a database of its own (storetest.Open), four at once
// (storetest.DefaultParallel), and each origin a copy of the one testdata/origin.sh origin built
// for the binary (mergewindowtest.Main).
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) }))
}

// These acceptance tests need a database in CI, where a skip would count as a pass.
func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s to run this acceptance test", storetest.DatabaseURLEnv)
	}
}
