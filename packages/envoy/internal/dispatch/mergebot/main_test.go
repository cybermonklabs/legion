package mergebot_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestMain runs the bot's tests that record, each on a database of its own (storetest.Open), four
// at once (storetest.DefaultParallel); the rules' tests open none.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// requireDatabaseInCI skips a test that records outside CI with no database, and fails it in CI,
// where a skip would count as a pass.
func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s to run this test", storetest.DatabaseURLEnv)
	}
}
