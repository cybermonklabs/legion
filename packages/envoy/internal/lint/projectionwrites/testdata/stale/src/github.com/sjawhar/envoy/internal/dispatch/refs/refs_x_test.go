package refs_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The external test package of refs is a root whose closure holds refs and not api.
func TestStamp(t *testing.T) {
	refs.QueueStamp(1)
	refs.QueueOther("x")
}
