package mergebot_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) }))
}

func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if _, set, _ := testdb.Server(); !set {
		testdb.SkipOutsideCI(t, "set %s or a populated variable named by %s to run this test", testdb.DatabaseURLEnv, testdb.DatabaseURLFromEnv)
	}
}
