//go:build testhooks

package workflow_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	pmdoc.CreateStagedForTest()
	testserver.UseTaskWorkflowFixtureCopies()
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m, apptest.Table(true), apptest.Table(false)) }))
}
