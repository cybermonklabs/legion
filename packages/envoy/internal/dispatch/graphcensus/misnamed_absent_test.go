package graphcensus_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests through the Dispatch harness's Main inside cmdtest.Run, which
// makes the directory the dispatch-seed binary store_drives_test.go builds is written into and
// removes it once the tests end. It has a past-time answer that names what it may not leave out
// fail its test (api.PanicOnMisnamedAbsentForTest), as in every test binary that links
// internal/dispatch/api. It is the external test package's, since internal/dispatch/api imports
// this package, so none of the package's own tests can import it.
func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	os.Exit(cmdtest.Run(func() int { return storetest.Main(m) }))
}
