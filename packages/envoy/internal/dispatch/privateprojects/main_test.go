package privateprojects

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain drops the databases the package's tests cloned (storetest.Run) and the binaries they
// built, and runs the tests through testwait.Run (cmdtest.Main).
func TestMain(m *testing.M) {
	os.Exit(storetest.Run(func() int { return cmdtest.Main(m) }))
}
