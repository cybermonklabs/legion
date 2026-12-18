package conflicts_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// TestMain runs the tests through mergewindowtest.Main: the first test that makes an origin builds
// testdata/origin.sh's origin for the binary, and each test's mergewindowtest.NewOrigin copies it.
func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }
