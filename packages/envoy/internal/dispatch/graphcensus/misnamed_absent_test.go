package graphcensus_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the store harness inside cmdtest.Run, which creates the directory for
// store_drives_test.go's dispatch-seed binary and removes it once the tests end.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return storetest.Main(m) }))
}
