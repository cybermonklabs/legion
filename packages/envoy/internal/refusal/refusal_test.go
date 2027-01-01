package refusal

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestACauseNamedOtherPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Errorf("a cause named %q was declared, want a panic: it would count in the series of what has no cause", metrics.Other)
		}
	}()
	newCause(metrics.Other, false)
}
