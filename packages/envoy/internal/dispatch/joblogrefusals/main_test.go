package joblogrefusals

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests and removes the databases they clone their pools from
// (storetest.Main).
func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}
