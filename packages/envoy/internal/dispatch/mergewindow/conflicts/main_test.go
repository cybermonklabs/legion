package conflicts_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// TestMain builds testdata/origin.sh's origin once for the binary, which each test's
// mergewindowtest.NewOrigin copies (mergewindowtest.Main).
func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }
