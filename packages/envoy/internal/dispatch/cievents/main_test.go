package cievents

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests through testwait.Run and removes the databases they clone their
// pools from (storetest.Main). It is the package's one TestMain.
func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}
