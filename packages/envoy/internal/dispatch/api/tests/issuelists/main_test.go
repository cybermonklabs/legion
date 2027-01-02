//go:build testhooks

package issuelists_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built, and makes
// the list corpus first for the tests that open it (eagerTemplates).
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m, eagerTemplates) }))
}
