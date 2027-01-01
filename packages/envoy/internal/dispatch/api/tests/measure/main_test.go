//go:build testhooks

package measure_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
}
