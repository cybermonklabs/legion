//go:build testhooks

package workflow_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built. Run with
// PUSH_LOCK_DISPATCH_URL set, the binary is the dispatch command of the push-lock test instead.
func TestMain(m *testing.M) {
	if os.Getenv(pushLockDispatchURL) != "" {
		os.Exit(runPushLockDispatch())
	}
	pmdoc.CreateStagedForTest()
	testserver.UseTaskWorkflowFixtureCopies()
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
}
