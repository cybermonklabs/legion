package githubfake_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain drops the Dispatch databases the GraphQL test's passes open (storetest.Open). With
// DISPATCH_TEST_DATABASE_URL unset it opens none, and those passes skip.
func TestMain(m *testing.M) {
	os.Exit(storetest.Run(func() int { return testwait.Run(m) }))
}
