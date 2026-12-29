package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func testShapeJobs(tc *testCampaign, keep func(*campaignJob) bool) []string {
	var out []string
	for _, j := range tc.stateNow().Jobs {
		if j.Role == campaignRoleShape && keep(j) {
			out = append(out, j.Shape+"/"+string(j.Kind))
		}
	}
	return out
}

// Each case's first shape to be judged fails while the others' runs are under way.
func TestCampaignDecidesNoCaseBeforeEachOfItsShapesIsJudged(t *testing.T) {
	t.Parallel()
	outcomes := map[string][]string{"prod-32/first": {"fail"}, "n4-48/first": {"fail"}}
	for _, name := range []string{"large-48", "shared-64", "alone-32", "n4-48-inrow", "ep-32-cache"} {
		outcomes[name+"/first"] = []string{"measures-late"}
	}
	tc := newTestCampaign(t, outcomes)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if ladder := testShapeJobs(tc, func(j *campaignJob) bool { return j.Kind == shapeKindLadder }); len(ladder) != 0 {
		t.Errorf("the campaign ran %v while the case's other shapes were under way and passed", ladder)
	}
	if o := tc.stateNow().Outcome; o == nil || o.Named == "" {
		t.Errorf("the campaign ended with %+v, want a named shape", o)
	}
}

func TestCampaignGivesALadderTierThatPassesItsSecondRun(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"prod-32/first": {"fail"}, "large-48/first": {"fail"}, "shared-64/first": {"fail"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if runs := testShapeJobs(tc, func(j *campaignJob) bool { return j.Shape == "shared-96" && !j.Kind.control() }); !slices.Equal(runs, []string{"shared-96/ladder", "shared-96/second"}) {
		t.Errorf("shared-96 ran %v, want its ladder run and its second run", runs)
	}
}

func TestCampaignRunsTheFirstShapeAloneUntilItsWord(t *testing.T) {
	t.Parallel()
	const word = "dispatch://example/comment/first-passed"
	tc := newTestCampaign(t, nil)
	made := func(j *campaignJob) bool { return j.State != jobQueued }
	err := tc.run(append(slices.Clone(tc.start), "-first-alone", "prod-32")...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-first-passed") {
		t.Fatalf("the campaign ended with %v, want a wait for -first-passed; it printed:\n%s", err, &tc.out)
	}
	if runs := testShapeJobs(tc, made); !slices.Equal(runs, []string{"prod-32/first"}) {
		t.Errorf("before the word the campaign made %v, want prod-32's first run alone", runs)
	}
	if i := slices.IndexFunc(tc.stateNow().Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDerive }); i >= 0 {
		t.Error("before the word the campaign moved a copy")
	}
	if len(tc.cluster.yields) != 0 {
		t.Errorf("the campaign cut the steps %v of the run that goes alone, for runs that wait for its word", tc.cluster.yields)
	}
	if err := tc.run("-state", tc.state, "-resume"); !errors.As(err, &exit) || exit.status != campaignExitWaits || len(testShapeJobs(tc, made)) != 1 {
		t.Errorf("taken up without the word the campaign ended with %v and made %v, want it to wait still", err, testShapeJobs(tc, made))
	}
	if err := tc.run("-state", tc.state, "-resume", "-first-passed", word); err != nil || len(testShapeJobs(tc, made)) < 2 {
		t.Fatalf("with the word the campaign ended with %v and made %v; it printed:\n%s", err, testShapeJobs(tc, made), &tc.out)
	}
	if err := tc.run("-state", tc.state, "-resume", "-first-passed", word); err == nil || !strings.Contains(err.Error(), "-first-passed") {
		t.Errorf("a second word ended with %v, want its refusal", err)
	}
}

func TestCampaignRunsAFirstPairUntilItsWord(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	made := func(j *campaignJob) bool { return j.State != jobQueued }
	err := tc.run(append(slices.Clone(tc.start), "-first-alone", "prod-32,large-48")...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-first-passed") {
		t.Fatalf("the campaign ended with %v, want a wait for -first-passed; it printed:\n%s", err, &tc.out)
	}
	runs := testShapeJobs(tc, made)
	slices.Sort(runs)
	if !slices.Equal(runs, []string{"large-48/first", "prod-32/first"}) {
		t.Errorf("before the word the campaign made %v, want the first runs of the pair alone", runs)
	}
	unknown := newTestCampaign(t, nil)
	if err := unknown.run(append(slices.Clone(unknown.start), "-first-alone", "prod-32,no-shape")...); err == nil || !strings.Contains(err.Error(), "no-shape") {
		t.Errorf("a pair with an unknown shape ended with %v, want its refusal by name", err)
	}
}

func TestCampaignLeavesANamedRunsInstance(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		outcome map[string][]string
		left    bool
	}{{nil, true}, {map[string][]string{"shared-64/first": {"pod-dies"}}, false}} {
		tc := newTestCampaign(t, c.outcome)
		if err := tc.run(append(testDryRunStart(tc.start), "-leave-instance", "shared-64")...); err != nil {
			t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
		}
		jobs := tc.stateNow().Jobs
		i := slices.IndexFunc(jobs, func(j *campaignJob) bool { return j.Shape == "shared-64" && j.Kind == shapeKindFirst })
		if i < 0 || !slices.Contains(jobs[i].Args, "--keep-instance") {
			t.Fatalf("shared-64's first run was not started with --keep-instance: %+v", jobs)
		}
		deleted := slices.ContainsFunc(jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == jobs[i].Name })
		if deleted == c.left {
			t.Errorf("with the outcome %v the campaign deleted the instance that it was to leave: %t, want %t", c.outcome, deleted, !c.left)
		}
	}
	tc := newTestCampaign(t, nil)
	if err := tc.run(append(testDryRunStart(tc.start), "-leave-instance", "no-shape")...); err == nil || !strings.Contains(err.Error(), "no-shape") {
		t.Errorf("-leave-instance of an unknown shape ended with %v, want its refusal by name", err)
	}
}

// A dry run judges a run as soon as its mark is fetched.
func TestCampaignJudgesARunOnceItsJudgesInputIsFetched(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"prod-32/first": {"input-after-mark"}})
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
}
