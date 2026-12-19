package mergewindow_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testskip"
)

// mergewindowTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. TestMain sets it before storetest.Run parses the command line, so a -parallel there
// still wins. It is two rather than storetest's four: in CI's envoy-go leg 5 the package's
// top-level tests summed 43.6 s and 63.1 s of elapsed time in package times of 25.2 s and 34.6 s
// at four, and 40.2 s in 30.2 s at two; of the 12 leaves that read over 1 s in those two runs at
// four, 11 read between 0.3 s and 0.9 s at two.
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

// These acceptance tests need a database in CI, where a skip would count as a pass.
func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if _, set, _ := testdb.Server(); !set {
		testskip.SkipOutsideCI(t, "set %s to run this acceptance test", testdb.DatabaseURLEnv)
	}
}
