package main

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testLoadgenEnv = "LOADTEST_TEST_RUNS_LOADGEN"

// TestMain runs loadgen itself where testLoadgenEnv is set, so a test's script can call the test
// binary as loadgen. It removes binaries built by loadtest tests (cmdtest.Run) and drops isolated Dispatch
// databases opened via storetest.Open (storetest.Run). When DISPATCH_TEST_DATABASE_URL is unset,
// storetest.Run opens no admin pool and non-Postgres tests run normally.
func TestMain(m *testing.M) {
	if os.Getenv(testLoadgenEnv) != "" {
		main()
		return
	}
	os.Exit(cmdtest.Run(func() int {
		return storetest.Run(func() int { return testwait.Run(m) })
	}))
}
