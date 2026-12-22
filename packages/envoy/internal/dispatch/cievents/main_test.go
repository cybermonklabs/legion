package cievents

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain removes the databases the package's tests clone their pools from (storetest.Run). It is
// the package's one TestMain.
func TestMain(m *testing.M) {
	os.Exit(storetest.Run(m.Run))
}
