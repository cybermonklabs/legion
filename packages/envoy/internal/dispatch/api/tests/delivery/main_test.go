//go:build testhooks

package delivery_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built. It makes
// the deep finished-task-window history beside the tests once a test asks for it
// (testserver.RunTestsBeside), so the test that asks waits for it in a wait the case cap charges
// to no case.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int {
		return testserver.RunTestsBeside(m, func() []storetest.Filled { return nil }, func() []storetest.Filled {
			return []storetest.Filled{deepFinishedWindowHistory}
		})
	}))
}
