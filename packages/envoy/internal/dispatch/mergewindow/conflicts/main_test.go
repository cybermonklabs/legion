package conflicts_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }
