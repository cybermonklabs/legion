package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestCampaignHoldsACopysRunsUntilTheWordOnItsWalkDepth(t *testing.T) {
	t.Parallel()
	const word = "dispatch://example/comment/walk-depth"
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"walk-depth-missed"}})
	err := tc.run(tc.start...)
	st := tc.stateNow()
	held := copyOfState(st, 1, tableCopyPrepared)
	key := held.Instance + "@" + stampUTC(testCampaignSnapshot)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-walk-depth "+key+"=REFERENCE") {
		t.Fatalf("the campaign ended with %v, want a wait for -walk-depth %s=REFERENCE; it printed:\n%s", err, key, &tc.out)
	}
	if j := jobOfState(st, "prod-32", shapeKindFirst); j == nil || j.State != jobQueued {
		t.Errorf("prod-32's first run is %+v, want it queued until a word on the depth", j)
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, "-walk-depth "+key+"=REFERENCE") {
		t.Errorf("the result does not post the copy that waits for a word on its depth:\n%s", result)
	}
	if err := tc.run("-state", tc.state, "-resume", "-walk-depth", key+"="+word+","+tableVectorArmsEnv+"=off"); err == nil || !strings.Contains(err.Error(), tableVectorArmsEnv) {
		t.Errorf("a word that sets %s ended with %v, want its refusal: the shapes table sets it", tableVectorArmsEnv, err)
	}
	_ = tc.run("-state", tc.state, "-resume", "-walk-depth", key+"="+word+",DISPATCH_WALK_DEPTH=150")
	if run := jobOfState(tc.stateNow(), "prod-32", shapeKindFirst); !slices.Contains(tc.cluster.jobs[run.Name].args, "DISPATCH_WALK_DEPTH=150") {
		t.Errorf("with the word, prod-32's first run is %+v, want it made with DISPATCH_WALK_DEPTH=150; the campaign printed:\n%s", run, &tc.out)
	}
}

func TestCampaignGivesEachRunTheWalkDepthThatItsCopyChose(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"walk-depth-chosen"}})
	_ = tc.run(tc.start...)
	run := jobOfState(tc.stateNow(), "prod-32", shapeKindFirst)
	if run == nil || !slices.Contains(tc.cluster.jobs[run.Name].args, "DISPATCH_WALK_DEPTH=100") {
		t.Errorf("prod-32's first run is %+v, want it made with DISPATCH_WALK_DEPTH=100, the depth of its copy's prepare.json; the campaign printed:\n%s", run, &tc.out)
	}
}
