package store_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.UnderWriteOracle(func() int { return store.RunTestsForTest(m) }))
}
