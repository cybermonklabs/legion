package mergewindow_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func TestQueueCapNamesTheLayerBelowThatHoldsBackAReadyTopLayer(t *testing.T) {
	t.Parallel()
	bottom := pull(30, issueAt("ACME", 35), layerOf(7, "main"), changesRequested)
	top := pull(31, issueAt("ACME", 15), layerOf(7, "b30"))
	lower := pull(40, issueAt("ACME", 45))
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
