package integration_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}
