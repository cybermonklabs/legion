package embedharness

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel),
// under storetest.Main, which drops the template the tests' databases are cloned from.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}
