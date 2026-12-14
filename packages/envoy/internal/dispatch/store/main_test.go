package store_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain is external because storetest imports store: storetest.Run lets a test of this
// package restore a database through storetest.Restore.
func TestMain(m *testing.M) {
	os.Exit(storetest.Run(func() int { return store.RunTestsForTest(m) }))
}
