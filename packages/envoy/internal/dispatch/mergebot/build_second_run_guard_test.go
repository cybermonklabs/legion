package mergebot

import (
	"context"
	"testing"
	"time"
)

type supersededCauses struct{ *memJournal }

func (j supersededCauses) RecordBuildCause(ctx context.Context, e BuildEvent) (Cause, error) {
	if e.FinalizesCause {
		return Cause{}, ErrBuildCauseSuperseded
	}
	return j.memJournal.RecordBuildCause(ctx, e)
}

// TestBuildLeavesASupersededInterimCauseToTheSecondRun: a pod that finds the interim cause with no
// second run due, after another pod started the second run, leaves the run to that push. The store
// refuses the final cause, and the step ends with no verdict, no push and no error, and says the
// staging moved, so the bot reads the staging again at once and follows the second run.
func TestBuildLeavesASupersededInterimCauseToTheSecondRun(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.failA()
	changes := memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"other.txt"}}}}
	on, started := r.bot()
	on.StagingGitHub = changes
	r.stepBot(on)
	if len(started.pushes) != 1 || started.pushes[0].Reason != PushSecondRun {
		t.Fatalf("pushes %+v; want the second run", started.pushes)
	}
	r.tester.SecondRuns = false
	r.tester.Journal = supersededCauses{r.jr}
	off, stale := r.bot()
	off.StagingGitHub = changes
	r.now = r.now.Add(time.Second)
	r.s.Pushes = []StagingPush{r.s.Pushes[0]}
	moved, err := off.stepTester(context.Background(), r.s, r.push, r.now, &causeCache{})
	if err != nil || !moved || len(stale.pushes) != 0 || len(stale.ended)+len(stale.unknown)+len(stale.stalled) != 0 {
		t.Fatalf("step: moved %t, %v, pushes %+v, ends %v %v %v; want the run left to the second run and the staging read again",
			moved, err, stale.pushes, stale.ended, stale.unknown, stale.stalled)
	}
}

// TestBuildFlakyTestsNeedTheSecondRunsTargetReports: a second run whose accepted pass has no
// recorded target reports is no result for the tester, so it writes no flaky test either.
func TestBuildFlakyTestsNeedTheSecondRunsTargetReports(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.recordRun(r.push, map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}}, BuildFailed)
	second := namedSecondRun("//a:a_test")
	r.recordRun(second, nil, BuildPassed)
	r.jr.mu.Lock()
	for i, e := range r.jr.events {
		if e.Push == second.N && e.Kind == BuildResult {
			r.jr.events[i].TargetReportsDigest = ""
		}
	}
	r.jr.mu.Unlock()
	if flaky := r.writeFlakyTests(second); len(flaky) != 0 {
		t.Fatalf("flaky tests = %v; want none from a pass with no recorded target reports", flaky)
	}
}

// TestBuildFlakyTestsNeedTheSecondRunsListedTargets: a second run whose accepted failed result
// lists no failed part, as a result an earlier release journaled can, writes no flaky test: a
// named target that the result does not list is not known to pass.
func TestBuildFlakyTestsNeedTheSecondRunsListedTargets(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.recordRun(r.push, map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}}, BuildFailed)
	second := namedSecondRun("//a:a_test")
	r.push = second
	r.recordRun(second, map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}}, BuildFailed)
	r.jr.mu.Lock()
	for i, e := range r.jr.events {
		if e.Push == second.N && e.Kind == BuildResult {
			r.jr.events[i].FailedParts = nil
		}
	}
	r.jr.mu.Unlock()
	if flaky := r.writeFlakyTests(second); len(flaky) != 0 {
		t.Fatalf("flaky tests = %v; want none from a result that lists no failed part", flaky)
	}
}
