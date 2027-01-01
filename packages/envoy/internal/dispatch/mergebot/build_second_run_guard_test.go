package mergebot

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

type supersededCauses struct{ *memJournal }

func (j supersededCauses) RecordBuildCause(ctx context.Context, e BuildEvent) (Cause, bool, error) {
	if e.FinalizesCause {
		return Cause{}, false, ErrBuildCauseSuperseded
	}
	return j.memJournal.RecordBuildCause(ctx, e)
}

// TestBuildLeavesASupersededComparisonToTheSecondRun: a pod that finds the first run's comparison
// with the base with no second run due, after another pod started the second run, leaves the run
// to that push. The store refuses the final cause, and the step ends with no verdict, no push and
// no error, and says the staging moved, so the bot reads the staging again at once and follows
// the second run.
func TestBuildLeavesASupersededComparisonToTheSecondRun(t *testing.T) {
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

// TestBuildSecondRunDespiteAMemberNotReady: a member that is not ready at the first run's end
// does not take the second run from the others. A test that fails once and then passes removes no
// pull request; the member that is not ready leaves at the second run's end, and the rest take its
// result.
func TestBuildSecondRunDespiteAMemberNotReady(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.failA()
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"other.txt"}}}}
	r.draftInWindow(b, 2)
	r.stepBot(b)
	r.finishSecondRun(b, stagings, func() { r.partsRun(nil) }, "//a:a_test")
	if !slices.Equal(stagings.ended, []StagingVerdict{StagingPassed}) || len(stagings.left) != 1 || len(stagings.left[0]) != 1 ||
		stagings.left[0][0].Number != 2 || stagings.left[0][0].Reason != LeftNotReady {
		t.Fatalf("ends %v, departures %+v; want the group to pass with #2 alone leaving, not ready", stagings.ended, stagings.left)
	}
}

// TestBuildFullSecondRunIsTheSecondRun: a first run with missing output outside its failed tests
// runs its second run in full, with the reason second_run and the first run in named_of. That run
// is judged: a test that fails again there runs no third time.
func TestBuildFullSecondRunIsTheSecondRun(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	failed := func() map[string][]byte {
		objects := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
		objects[BuildFailedObject] = rigFailedTargetFile("//a:a_test", "FAILED", "", "", false)
		return objects
	}
	parts := r.toParts(jobRun{})
	r.run(parts[0], jobRun{objects: failed()})
	other := r.partObjects(2, 0, nil)
	delete(other, "testlogs/b/b_test/test.xml")
	r.run(parts[1], jobRun{objects: other})
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"other.txt"}}}}
	r.stepBot(b)
	if !fullSecondRun(stagings) {
		t.Fatalf("ends %v %v, pushes %+v; want a full second run after push 1", stagings.ended, stagings.unknown, stagings.pushes)
	}
	r.push = stagings.pushes[0]
	if read := r.partsRun(map[int]jobRun{1: {objects: failed()}}); read.State != BuildFailed {
		t.Fatalf("full second run: state %v (%s); want a failure", read.State, read.Reason)
	}
	r.stepBot(b)
	if len(stagings.pushes) != 1 || !slices.Equal(stagings.ended, []StagingVerdict{StagingLeaves}) || len(stagings.left[0]) != 1 || stagings.left[0][0].Number != 1 {
		t.Fatalf("pushes %+v, ends %v %v, departures %+v; want #1 to leave by the full second run's cause, with no third run",
			stagings.pushes, stagings.ended, stagings.unknown, stagings.left)
	}
}

// TestBuildFullSecondRunWritesFlakyTests: the flaky tests of a full second run are the first run's
// failed tests that pass in it.
func TestBuildFullSecondRunWritesFlakyTests(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.recordRun(r.push, map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}}, BuildFailed)
	second := StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2", Reason: PushSecondRun, NamedOf: 1}
	r.recordRun(second, nil, BuildPassed)
	if flaky := r.writeFlakyTests(second); len(flaky) != 1 || flaky["//a:a_test"] == "" {
		t.Fatalf("flaky tests = %v; want //a:a_test from the full second run", flaky)
	}
}

// TestBuildNamedTargetsFitTheJobCommand: the longest list of targets that a named-test run takes
// keeps a native Job's command, one environment variable (RT_CMD), under the 128 KiB that Linux
// allows an environment string, for the plan and for a part. The list goes packed, so a failure of
// 5000 targets of the repository's shape still runs as a named run.
func TestBuildNamedTargetsFitTheJobCommand(t *testing.T) {
	t.Parallel()
	shaped := make([]string, 5000)
	for i := range shaped {
		shaped[i] = fmt.Sprintf("//packages/envoy/internal/dispatch/package_%d/tests:package_test_shard_%d", i/7, i)
	}
	if value := len(namedTargetsValue(shaped)); value > maxNamedTargetsBytes {
		t.Fatalf("a list of %d targets of the repository's shape takes %d bytes; want at most %d, so that it runs as a named run",
			len(shaped), value, maxNamedTargetsBytes)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	pool := make([]string, 8000)
	for i := range pool {
		pool[i] = fmt.Sprintf("//p%016x:t_%016x_test", rng.Uint64(), rng.Uint64())
	}
	named := pool[:sort.Search(len(pool)+1, func(n int) bool { return len(namedTargetsValue(pool[:n])) > maxNamedTargetsBytes })-1]
	if value := len(namedTargetsValue(named)); value > maxNamedTargetsBytes || value < maxNamedTargetsBytes-200 {
		t.Fatalf("the named list takes %d bytes; want it just under %d", value, maxNamedTargetsBytes)
	}
	settings := newBuildRig(t).tester.Settings
	settings.RemoteCache = "grpcs://remote-cache.example.invalid:443"
	settings.CacheCredentialHelper = "remote-cache.example.invalid=/usr/local/bin/bazel-cache-credential"
	settings.WriterPin = map[string]WriterPin{BuildArchNative: {URL: "https://storage.googleapis.com/bucket/writer/failed-target-writer.tar.gz",
		SHA256: strings.Repeat("a", 64)}}
	settings.BazelOptions = []string{"--config=ci", "--remote_download_minimal", "--test_output=errors", "--keep_going"}
	for _, role := range []string{BuildRolePlan, BuildRolePart} {
		req := buildJobRequest{Name: "mbb-0194abcd-2-abcdef-plan", Role: role, Arch: BuildArchNative, Part: 20, Parts: 20,
			Commit: strings.Repeat("c", 40), Base: strings.Repeat("b", 40), PlanJob: "mbb-0194abcd-2-abcdef-plan", Named: named}
		if size := len("RT_CMD=") + len(settings.command(req)) + 1; size >= 128<<10 {
			t.Fatalf("a %s Job's RT_CMD takes %d bytes; Linux refuses an environment string of %d bytes or more", role, size, 128<<10)
		}
	}
}
