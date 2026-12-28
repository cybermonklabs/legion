package inbox_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultDecorators(asof.Decorate)
	storetest.Main(m)
}
