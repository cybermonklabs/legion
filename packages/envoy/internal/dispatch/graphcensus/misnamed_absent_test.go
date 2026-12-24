package graphcensus_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

<<<<<<< ours
// TestMain runs the store harness inside cmdtest.Run, which creates the directory for
// store_drives_test.go's dispatch-seed binary and removes it once the tests end.
||||||| base
// TestMain enables misnamed-answer panics and runs the store harness inside cmdtest.Run.
// cmdtest.Run creates the directory for store_drives_test.go's dispatch-seed binary and removes
// it once the tests end. This external package can import api without a cycle through docs and
// graphcensus.
=======
>>>>>>> theirs
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return storetest.Main(m) }))
}
