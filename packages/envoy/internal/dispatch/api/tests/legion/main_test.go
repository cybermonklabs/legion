//go:build testhooks

package legion_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	pmdoc.CreateStagedForTest()
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
}
