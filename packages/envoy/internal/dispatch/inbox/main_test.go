package inbox_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain opens each test's store under the cut decorator, as the server opens the pool it serves
// from (asof.WithCutDecorator), so a read of the Inbox at a cut reads through it.
func TestMain(m *testing.M) {
	storetest.SetDefaultPoolOptions(asof.WithCutDecorator(storetest.DoneHistoryGate()))
	storetest.Main(m)
}
