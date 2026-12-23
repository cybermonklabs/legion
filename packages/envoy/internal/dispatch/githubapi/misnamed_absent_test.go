package githubapi

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain opts this test binary into failing on misnamed past-time answers rather than taking
// the API's server behavior, and resolves the template storetest.Open clones.
func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	os.Exit(storetest.Main(m))
}
