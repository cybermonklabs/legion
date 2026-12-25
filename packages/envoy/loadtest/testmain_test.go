package main

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain removes binaries built by loadtest tests (cmdtest.Run) and drops isolated Dispatch
// databases opened via storetest.Open (storetest.Run). When DISPATCH_TEST_DATABASE_URL is unset,
// storetest.Run opens no admin pool and non-Postgres tests run normally.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int {
		return storetest.Run(func() int { return testwait.Run(m) })
	}))
}
