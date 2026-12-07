package textversions

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests 4 at once by default (storetest.SetDefaultParallel), each on
// a database of its own, and drops the databases they clone (storetest.MainEager). Before the
// tests it makes the two filled templates, sizeTemplate and sweepTemplate, each of which one test
// clones (TestTheSpecVectorIsStoredOnceAndTheTableKeepsItsSizePerVersion and
// TestTheSweepStoresAReplacedIssueVersionsSpecVectorOnce). So making them here moves each
// fixture's write and fill out of that test and its leaves, and saves no work. Every run of the
// binary pays for both, about 12 s in the pod (10 s the size test's, 2 s the sweep test's), a run
// of other tests by name included, such as the run of the two hold tests alone in CI's step "Test
// the rows whose bound is on time, alone" (.github/workflows/ci-job-envoy-go.yaml).
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m, sizeTemplate, sweepTemplate))
}
