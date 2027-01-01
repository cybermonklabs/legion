package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func testWaitsForTheWalkDepth(t *testing.T, tc *testCampaign, err error, shape string) {
	t.Helper()
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), campaignWalkDepthWait) {
		t.Fatalf("the campaign ended with %v, want a wait for %s; it printed:\n%s", err, campaignWalkDepthWait, &tc.out)
	}
	if j := jobOfState(tc.stateNow(), shape, shapeKindFirst); j == nil || j.State != jobQueued {
		t.Errorf("%s's first run is %+v, want it queued until the word on the depth", shape, j)
	}
}

func testFirstRunWalks(t *testing.T, tc *testCampaign, shape, setting string) {
	t.Helper()
	run := jobOfState(tc.stateNow(), shape, shapeKindFirst)
	if run == nil || tc.cluster.jobs[run.Name] == nil || !slices.Contains(tc.cluster.jobs[run.Name].args, setting) {
		t.Errorf("%s's first run is %+v, want it made with %s; the campaign printed:\n%s", shape, run, setting, &tc.out)
	}
}

func TestCampaignHoldsItsRunsUntilTheWordOnTheWalkDepthWhereACopyChoseNone(t *testing.T) {
	t.Parallel()
	const word = "dispatch://example/comment/walk-depth"
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"walk-depth-missed"}})
	testWaitsForTheWalkDepth(t, tc, tc.run(tc.start...), "prod-32")
	if result := testCampaignResult(t, tc); !strings.Contains(result, campaignWalkDepthWait) {
		t.Errorf("the result does not say that the runs wait for a word on the depth:\n%s", result)
	}
	if err := tc.run("-state", tc.state, "-resume", "-walk-depth", word+","+tableVectorArmsEnv+"=off"); err == nil || !strings.Contains(err.Error(), tableVectorArmsEnv) {
		t.Errorf("a word that sets %s ended with %v, want its refusal: the shapes table sets it", tableVectorArmsEnv, err)
	}
	_ = tc.run("-state", tc.state, "-resume", "-walk-depth", word+",DISPATCH_WALK_DEPTH=150")
	testFirstRunWalks(t, tc, "prod-32", "DISPATCH_WALK_DEPTH=150")
}

func TestCampaignHoldsItsRunsWhereTwoCopiesChoseDifferentWalkDepths(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"walk-depth-chosen"}, tableCopyAPrime: {"walk-depth-deeper"}})
	testWaitsForTheWalkDepth(t, tc, tc.run(tc.start...), "n4-48-inrow")
}

func TestCampaignGivesEachRunTheWalkDepthThatItsCopiesChose(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"walk-depth-chosen"}, tableCopyAPrime: {"walk-depth-chosen"}})
	_ = tc.run(tc.start...)
	testFirstRunWalks(t, tc, "prod-32", "DISPATCH_WALK_DEPTH=100")
	testFirstRunWalks(t, tc, "n4-48-inrow", "DISPATCH_WALK_DEPTH=100")
}
