package main

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const testLoadgenEnv = "LOADTEST_TEST_RUNS_LOADGEN"

// eagerTemplates are the filled templates that TestMain makes, so no test that reads one pays its seed
// inside a case; the file of the tests that read one adds it.
var eagerTemplates []storetest.Filled

// TestMain runs loadgen itself where testLoadgenEnv is set, so a test's script can call the test
// binary as loadgen. It removes binaries built by loadtest tests (cmdtest.Run) and drops isolated Dispatch
// databases opened via storetest.Open (storetest.MainEager). When DISPATCH_TEST_DATABASE_URL is unset,
// storetest opens no admin pool and non-Postgres tests run normally. Each store gets the decorator that
// cmd/dispatch gives its own (asof.Decorate): without it a read with as_of answers the present, and says nothing.
func TestMain(m *testing.M) {
	if os.Getenv(testLoadgenEnv) != "" {
		main()
		return
	}
	storetest.SetDefaultDecorators(asof.Decorate)
	os.Exit(cmdtest.Run(func() int {
		return storetest.MainEager(m, eagerTemplates...)
	}))
}

func TestPhasesAreShown(t *testing.T) { t.Error("this case fails so that the phases are shown") }
