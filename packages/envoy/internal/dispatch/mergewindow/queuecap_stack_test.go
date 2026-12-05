package mergewindow_test

// Tester-written: this file pins a defect the change's independent tester found, for the
// implementer to make pass. The tester owns the test; the fix does not change it.

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A layer of a GitHub stack enters the merge queue only once every layer below it has landed:
// GitHub refuses enqueuePullRequest for a pull request in a stack, and the merger lands a stack
// bottom first, taking it apart once no layer below its own is open
// (packages/daemon/internal/prompts/roles/merger.md, step 1). A ready upper layer lends its
// rank to the layers below it, so a two-layer stack's layers stand at one effective rank. With
// one free place, the place must go to the bottom layer, which can use it: a success on the top
// layer while the bottom waits for the cap lets neither in, and every pull request below them
// waits on a place no one takes.
func TestQueueCapGivesAFreePlaceToTheStackLayerThatCanEnter(t *testing.T) {
	t.Parallel()
	approvedFirst, approvedLater := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	bottom := pull(30, issueRank(2, "ACME", "M"), layerOf(7, "main"), approvedAt(approvedLater))
	top := pull(31, issueRank(2, "ACME", "M"), layerOf(7, "b30"), approvedAt(approvedFirst))
	e := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), bottom, top)...))
	requireKind(t, e.Heads, 30, mergewindow.Free, freeTitle(30))
	for _, a := range e.Admissions {
		if a.Number == 30 && a.Kind != mergewindow.Free {
			t.Fatalf("admission %+v: the bottom layer of the stack waits, want it given the free place", a)
		}
	}
}
