package mergewindow_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func TestQueueCapGivesAFreePlaceToTheStackLayerThatCanEnter(t *testing.T) {
	t.Parallel()
	approvedFirst, approvedLater := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	bottom := pull(30, issueAt("ACME", 35), layerOf(7, "main"), approvedAt(approvedLater))
	top := pull(31, issueAt("ACME", 35), layerOf(7, "b30"), approvedAt(approvedFirst))
	e := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), bottom, top)...))
	requireKind(t, e.Heads, 30, mergewindow.Free, freeTitle(30))
	for _, a := range e.Admissions {
		if a.Number == 30 && a.Kind != mergewindow.Free {
			t.Fatalf("admission %+v: the bottom layer of the stack waits, want it given the free place", a)
		}
	}
}
