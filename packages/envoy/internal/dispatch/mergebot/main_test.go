package mergebot_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testskip"
)

// TestMain runs the bot's tests that record, each on a database of its own (storetest.Open), four
// at once (storetest.DefaultParallel); the rules' tests open none. Each origin is a copy of the
// one testdata/origin.sh origin built for the binary (mergewindowtest.Main).
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) }))
}

// requireDatabaseInCI uses the test server testdb.Server answers, set directly or through the
// variable DISPATCH_TEST_DATABASE_URL_FROM names. It skips a missing database locally and fails in
// CI, where a skip would hide it.
func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if _, set, _ := testdb.Server(); !set {
		testskip.SkipOutsideCI(t, "set %s or a populated variable named by %s to run this test", testdb.DatabaseURLEnv, testdb.DatabaseURLFromEnv)
	}
}
