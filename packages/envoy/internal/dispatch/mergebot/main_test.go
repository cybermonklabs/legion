package mergebot_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Run(func() int {
		return mergewindowtest.Run(func() int { return testnats.Main(m) })
	}))
}

func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	from := os.Getenv(storetest.DatabaseURLFromEnv)
	if (from == "" || os.Getenv(from) == "") && os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s or a populated variable named by %s to run this test", storetest.DatabaseURLEnv, storetest.DatabaseURLFromEnv)
	}
}
