package main

import (
	"strings"
	"testing"
)

// Each recompute line of the live hub says that the hub's expiry of a view is outside the
// recompute series, beside whatever else it says; the dirty-age line says nothing of it.
func TestEachRecomputeLineSaysExpiryIsOutsideItsSeries(t *testing.T) {
	t.Parallel()
	for _, m := range hubMeasures(judgeInput{Merges: &mergesRecord{}}) {
		says := strings.Contains(m.Reason, "expiry")
		switch m.ID {
		case measureHubRecomputeP95, measureHubRecomputeP99:
			if !says || !strings.Contains(m.Reason, "under 100") {
				t.Errorf("%s says %q; want its own reason and that the hub's expiry is outside the recompute series", m.ID, m.Reason)
			}
		default:
			if says {
				t.Errorf("%s says %q, which names the recompute series' scope", m.ID, m.Reason)
			}
		}
	}
}
