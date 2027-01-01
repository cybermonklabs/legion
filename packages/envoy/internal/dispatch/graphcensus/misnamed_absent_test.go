package graphcensus_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return storetest.Main(m) }))
}
