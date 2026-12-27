package main

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var eagerTemplates []storetest.Filled

// TestMain removes binaries built by loadtest tests (cmdtest.Run) and drops isolated Dispatch
// databases opened via storetest.Open (storetest.RunEager). Before the tests it makes each
// template of eagerTemplates, so no test that reads one pays its seed inside a case; where
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 lets the scale tests run, as the Job's scale-tests mode sets
// it, that is the template of Production's seeded corpus (productionTemplate). When
// DISPATCH_TEST_DATABASE_URL is unset, storetest.RunEager opens no admin pool and non-Postgres
// tests run normally.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int {
		return storetest.RunEager(func() int { return testwait.Run(m) }, eagerTemplates...)
	}))
}
