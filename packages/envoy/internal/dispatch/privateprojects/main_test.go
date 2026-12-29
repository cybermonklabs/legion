package privateprojects

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestMain drops the databases the package's tests cloned, and runs the tests through
// testwait.Run (storetest.Main).
func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}
