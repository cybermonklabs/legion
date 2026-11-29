package cireconcile

import (
	"context"
	"slices"
	"testing"
	"time"
)

// A repository one pass lists from its first open pull request to its last is handed to
// Reconciler.Listed with every number the listing answered, under the name GitHub gave it: the
// delivery reconcile's repair of a pull request whose close or merge never reached Dispatch. A pass
// cut short inside the repository hands nothing over, and neither does the pass that takes the
// repository up from the cursor it left, since each saw only part of the listing.
//
// The negative control is a walk that hands nothing over: the third pass then hands nothing too.
func TestARepositoryListedWholeHandsItsOpenPullRequestsOver(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.seedProjectDefault(rowRepository)
	h.listHeads(heads(45)...)
	type handed struct {
		repository string
		numbers    []int64
	}
	var calls []handed
	h.reconciler.Listed = func(_ context.Context, repository string, numbers []int64) error {
		calls = append(calls, handed{repository, slices.Clone(numbers)})
		return nil
	}
	h.reconciler.PassTimeout = 2 * time.Second
	h.boundEndsAtTheStall()
	h.github.stallQuery(gitHubRepository, 1, time.Minute)

	h.pass()
	if len(calls) != 0 {
		t.Fatalf("a pass cut short inside the repository handed %+v over, want nothing", calls)
	}
	h.github.stallQuery(gitHubRepository, 1, 0)
	h.pass()
	if len(calls) != 0 {
		t.Fatalf("a pass that took the repository up from a cursor handed %+v over, want nothing", calls)
	}
	h.pass()
	want := make([]int64, 0, 45)
	for number := int64(1); number <= 45; number++ {
		want = append(want, number)
	}
	if len(calls) != 1 || calls[0].repository != gitHubRepository || !slices.Equal(calls[0].numbers, want) {
		t.Fatalf("the pass that listed the repository whole handed %+v over, want %s with #1 to #45", calls, gitHubRepository)
	}
}
