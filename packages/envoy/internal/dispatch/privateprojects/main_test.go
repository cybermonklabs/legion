package privateprojects

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain drops the databases the package's tests cloned (storetest.Run).
func TestMain(m *testing.M) {
	os.Exit(storetest.Run(m.Run))
}
