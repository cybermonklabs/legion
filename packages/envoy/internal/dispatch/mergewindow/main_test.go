package mergewindow_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const mergewindowTestParallelism = 2

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(mergewindowTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	if os.Getenv(coldVerdictBuildSocketEnv) != "" {
		os.Exit(mergewindowtest.Main(m))
	}
	os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) }))
}

func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s to run this acceptance test", storetest.DatabaseURLEnv)
	}
}
