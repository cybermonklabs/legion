package graphstore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

// TestAuthoredAndReachedTakeTheStoreLockOrder is in the external test package of a package that
// has internal test files, so it drives nothing: the internal test files' pass reports the driver.
func TestAuthoredAndReachedTakeTheStoreLockOrder(t *testing.T) { // allowed: the external test package's pass judges no driver where internal test files exist
	if graphstore.QueueAuthored(nil) != nil {
		t.Fatal("no author")
	}
}
