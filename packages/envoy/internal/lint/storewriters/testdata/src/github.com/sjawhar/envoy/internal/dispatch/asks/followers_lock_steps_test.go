package asks_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
)

func TestAFollowTakesTheStoreLockOrder(t *testing.T) { // allowed: a driver an external test file declares, in a package with no internal test file
	if asks.Follow(nil) != nil {
		t.Fatal("no follow")
	}
}
