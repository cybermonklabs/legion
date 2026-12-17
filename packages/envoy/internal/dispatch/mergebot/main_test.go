package mergebot_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestMain runs the bot's tests that record, each on a database of its own (storetest.Open), four
// at once (storetest.DefaultParallel), and each origin a copy of the one testdata/origin.sh origin
// built for the binary (mergewindowtest.Main); the rules' tests open none. A process
// runDatabaseTestProcess started builds no origin (databaseTestProcess).
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	if os.Getenv(databaseTestProcess) == "1" {
		os.Exit(storetest.Main(m))
	}
	os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) }))
}

// requireDatabaseInCI uses storetest's direct or indirect database setting. It
// skips a missing database locally and fails in CI, where a skip would hide it.
func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	from := os.Getenv(storetest.DatabaseURLFromEnv)
	if (from == "" || os.Getenv(from) == "") && os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s or a populated variable named by %s to run this test", storetest.DatabaseURLEnv, storetest.DatabaseURLFromEnv)
	}
}
