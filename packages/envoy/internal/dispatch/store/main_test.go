package store_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.UnderWriteOracle(func() int { return store.RunTestsForTest(m) }))
}
