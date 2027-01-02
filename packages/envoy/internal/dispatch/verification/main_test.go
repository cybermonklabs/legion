package verification

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain prepares the database template of storetest.Open and the merge window's origins, which
// the package's Postgres tests and the writer's tests use.
func TestMain(m *testing.M) { os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) })) }
