package githubapi

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// TestMain has a past-time answer that names what it may not leave out fail its test
// (api.PanicOnMisnamedAbsentForTest), as in every test binary that links internal/dispatch/api,
// which this package imports.
func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	os.Exit(m.Run())
}
