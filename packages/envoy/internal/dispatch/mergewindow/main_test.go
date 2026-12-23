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

// TestMain runs the harness's tests, each on a database of its own (storetest.Open), two at once
// (mergewindowTestParallelism), and each origin a copy of the one testdata/origin.sh origin built
// for the binary (mergewindowtest.Main).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(mergewindowTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) }))
}

func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s to run this acceptance test", storetest.DatabaseURLEnv)
	}
}
