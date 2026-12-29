package conflicts_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }
