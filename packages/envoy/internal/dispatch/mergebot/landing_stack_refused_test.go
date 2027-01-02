package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// GitHub failed the stack merge of #2 and #3, and merged neither layer. The top layer leaves the
// landing as refused, with GitHub's reason, and the landing goes on: #2 merges alone, then #4. On a
// landing that ends at a failed stack merge, #4 does not merge and the landing fails.
func TestALandingGoesOnWithoutTheLayerWhoseStackMergeGitHubFailed(t *testing.T) {
	t.Parallel()
	r, g := newLandingRig(t, 2, 3)
	g.pending = 3
	r.landSteps(t, g, 2)
	if merges := g.merges(); !slices.Equal(merges, []string{"merge #1 head-1", "merge-async #3 head-3"}) {
		t.Fatalf("before GitHub failed the stack merge: merges = %v", merges)
	}
	g.mu.Lock()
	for _, req := range g.requests {
		req.status, req.reason = mergebot.StackMergeFailed, "Merge conflict, base and head differ"
	}
	g.stacks[2] = []int{2}
	g.pending = 0
	g.mu.Unlock()
	landUntilLanded(t, r, g, 8)
	requireDeparture(t, r, 3, mergebot.LeftRefused, "GitHub failed the stack merge of #3: Merge conflict, base and head differ")
	if d := departures(t, r, r.first(t).ID); len(d) != 1 {
		t.Fatalf("departures = %+v; want #3 alone", d)
	}
	requireLanded(t, r, g, "merge #1 head-1", "merge-async #3 head-3", "merge-async #2 head-2", "merge #4 head-4")
	if c := g.check("head-3"); c != "failure" {
		t.Fatalf("head-3 merge-bot = %q, want failure", c)
	}
}
