package githubapi

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	os.Exit(storetest.Main(m))
}
