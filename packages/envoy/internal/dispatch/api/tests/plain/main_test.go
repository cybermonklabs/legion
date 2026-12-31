//go:build testhooks

package plain_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int {
		code := testserver.RunTests(m)
		if code == 0 && os.Getenv(closeFixtureMode) == "build" {
			if err := verifyFullCloseTemplates(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		}
		return code
	}))
}
