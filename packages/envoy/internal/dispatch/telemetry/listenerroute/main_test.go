package listenerroute_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/listenerservertest"
)

func TestMain(m *testing.M) { os.Exit(listenerservertest.Main(m)) }
