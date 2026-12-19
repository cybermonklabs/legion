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

// requireDatabaseInCI uses the test server testdb.Server answers, set directly or through the
// variable DISPATCH_TEST_DATABASE_URL_FROM names. It skips a missing database locally and fails in
// CI, where a skip would hide it.
func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if _, set, _ := testdb.Server(); !set {
		testdb.SkipOutsideCI(t, "set %s or a populated variable named by %s to run this test", testdb.DatabaseURLEnv, testdb.DatabaseURLFromEnv)
	}
}
