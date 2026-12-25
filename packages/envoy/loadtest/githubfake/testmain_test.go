package githubfake_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain drops the Dispatch databases the tests open (storetest.Open). With
// DISPATCH_TEST_DATABASE_URL unset it opens none, and the tests that need one skip.
func TestMain(m *testing.M) {
	os.Exit(storetest.Run(func() int { return testwait.Run(m) }))
}
