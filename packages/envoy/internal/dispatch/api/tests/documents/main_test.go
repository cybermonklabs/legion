//go:build testhooks

package documents_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built. Two restore
// tests ask for the database without the switch functions, and every later migration runs to make it.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testserver.RunTestsBesideFrom(m, storetest.Without(upkeepSwitchFunctions)) }))
}
