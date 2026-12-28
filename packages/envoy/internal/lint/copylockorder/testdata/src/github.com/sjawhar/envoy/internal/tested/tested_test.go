package tested

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/helper"
)

func TestSettle(t *testing.T) { helper.Settle() }

// settleInATest holds the violating shape in a test file, which adds nothing to the program.
func settleInATest() {
	_ = docs.MarkPending()
	_ = docs.TakeCopyLock() // allowed: a test file adds nothing to the program
}
