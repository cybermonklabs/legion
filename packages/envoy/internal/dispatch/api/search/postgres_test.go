package search_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	os.Exit(apitest.Run(m.Run, storetest.Run))
}
