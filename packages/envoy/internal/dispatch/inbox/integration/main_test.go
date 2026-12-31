package integration_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultDecorators(asof.Decorate)
	os.Exit(storetest.Main(m))
}
