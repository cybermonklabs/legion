package envoy

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/listenerservertest"
)

// TestMain removes the listener binaries the tests that talk to the real listener built
// (listenerservertest).
func TestMain(m *testing.M) { os.Exit(listenerservertest.Main(m)) }
