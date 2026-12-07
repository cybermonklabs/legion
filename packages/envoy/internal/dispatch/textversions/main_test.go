package textversions

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests 4 at once by default (storetest.SetDefaultParallel), each on
// a database of its own, and drops the databases they clone (storetest.MainEager). Before the
// tests it makes the four filled templates, each of which some tests clone: kindsTemplate
// (TestTheSpecVectorPassNarrowsInBatchesAndBlocksNoReadOrWrite and
// TestTheRestoreWritesInBatchesWithinItsBounds), sweepTemplate, a copy of kindsTemplate
// (TestTheSweepStoresAReplacedIssueVersionsSpecVectorOnce), sizeTemplate, and sweptSizeTemplate, a
// copy of sizeTemplate (both TestTheSpecVectorIsStoredOnceAndTheTableKeepsItsSizePerVersion). So
// making them here moves each fixture's write, fill and, for the size test, sweep out of those
// tests and their leaves, and saves no work; a copy writes none of the rows of the template it
// copies again. Every run of the binary pays for all four, about 16 s in the pod: 13 s the size
// test's write and fill, 0.8 s its sweep, 0.5 s the short specs' write and fill, and 1.7 s the
// halved spec's on a copy of them. That is paid by a run of other tests by name too, such as the
// run of the two hold tests alone in CI's step "Test the rows whose bound is on time, alone"
// (.github/workflows/ci-job-envoy-go.yaml).
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m, kindsTemplate, sweepTemplate, sizeTemplate, sweptSizeTemplate))
}
