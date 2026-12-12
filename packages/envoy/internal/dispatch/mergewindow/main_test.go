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

// mergewindowTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Two, not four: at four, this package's tests in CI's envoy-go leg 5 ran only
// about 1.7 to 1.8 at once on average (its 144 top-level tests summed 43.6 s of elapsed time in a
// package that took 25.2 s in one run, and 63.1 s in 34.6 s in another), so each running test
// shared the runner's CPUs with the other three and its elapsed time grew with theirs. At two, each
// test's elapsed time stays nearer its own work.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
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
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s to run this acceptance test", storetest.DatabaseURLEnv)
	}
}
