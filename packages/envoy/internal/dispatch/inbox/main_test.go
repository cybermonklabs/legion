package inbox_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultPoolOptions(asof.WithCutDecorator())
	storetest.Main(m)
}
