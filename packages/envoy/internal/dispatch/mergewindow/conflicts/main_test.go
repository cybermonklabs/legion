package conflicts_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// TestMain runs the tests through mergewindowtest.Main, whose origin each test's
// mergewindowtest.NewOrigin copies.
func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }
