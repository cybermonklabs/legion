package textversions

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests 4 at once by default (storetest.SetDefaultParallel), each on
// a database of its own, and drops the databases they clone (storetest.MainEager). Before the
// tests it makes the two filled templates, sizeTemplate and sweepTemplate, so each test that
// clones one starts from its fixture filled with every row whole and pays for a clone alone.
// Every run of the binary builds both templates, a run of one other test by name included, about
// 12 s in the pod (10 s the size test's, 2 s the sweep test's): that buys one fixture, written
// once, for the tests that share it, rather than one written by each test in a leaf of its own.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m, sizeTemplate, sweepTemplate))
}
