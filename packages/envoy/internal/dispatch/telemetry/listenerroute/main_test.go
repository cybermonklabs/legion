package listenerroute_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerservertest"
)

func TestMain(m *testing.M) { os.Exit(listenerservertest.Main(m)) }
