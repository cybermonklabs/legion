package githubapi

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain resolves the template storetest.Open clones.
func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}
