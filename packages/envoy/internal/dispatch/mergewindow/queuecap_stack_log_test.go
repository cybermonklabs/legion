package mergewindow_test

// Tester-written: this file pins a defect the change's independent tester found, for the
// implementer to make pass. The tester owns the test; the fix does not change it.

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The pass's log alone must show whether a higher-ranked ready pull request waited for the cap
// while another was freed (admissionLog): the after-merge check reads it so. A ready top layer
// whose bottom layer is not ready cannot enter the queue before that layer, so it waits while a
// ready pull request of lower rank takes the free place. Its log line must then name the layer
// below it that holds it back, as the line of a top layer over a bottom with no approval does;
// a log line that names only the queue reads as a ready P0 left waiting for the cap while a P3
// was freed.
func TestQueueCapNamesTheLayerBelowThatHoldsBackAReadyTopLayer(t *testing.T) {
	t.Parallel()
	bottom := pull(30, issueRank(2, "ACME", "M"), layerOf(7, "main"), approvedEarlier)
	top := pull(31, issueRank(0, "ACME", "M"), layerOf(7, "b30"))
	lower := pull(40, issueRank(3, "ACME", "M"))
	e := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), bottom, top, lower)...))
	logged := mergewindow.AdmissionLog(e.Admissions)
	k := -1
	for n, line := range logged {
		if strings.HasPrefix(line, "#31 ") {
			k = n
		}
	}
	if k < 0 {
		t.Fatalf("the pass's log %q has no line for #31", logged)
	}
	if strings.HasPrefix(logged[k], "#31 waits") && !strings.Contains(logged[k], "#30") {
		t.Fatalf("#31's log line %q does not name #30, the layer below it that is not ready; the log reads as a ready pull request of higher rank waiting for the cap while a lower one is freed:\n%s", logged[k], strings.Join(logged, "\n"))
	}
}
