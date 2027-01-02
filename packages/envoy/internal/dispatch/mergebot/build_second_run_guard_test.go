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

// TestBuildSecondRunFailureSeenFirstThereProvesNoCause: a second run, full or named, confirms only
// the first run's failures that the base did not already have. A target that fails there and did
// not fail so in the first run, because its output was missing, Bazel blocked it or the base has
// the same failure, has failed once, so it makes no member leave: with no confirmed failure the
// group splits, and beside a confirmed failure only that failure's member leaves.
func TestBuildSecondRunFailureSeenFirstThereProvesNoCause(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		named []string
		base  bool
		again []string
		ended StagingVerdict
		left  []int
	}{
		{name: "full_second_run_after_missing_output", again: []string{"//b:b_test"}, ended: StagingSplits},
		{name: "named_second_run_after_a_blocked_target", named: []string{"//a:a_test", "//b:b_test"}, again: []string{"//b:b_test"}, ended: StagingSplits},
		{name: "full_second_run_after_a_base_failure", base: true, again: []string{"//a:a_test"}, ended: StagingSplits},
		{name: "confirmed_failure_beside_a_first_one", again: []string{"//a:a_test", "//b:b_test"}, ended: StagingLeaves, left: []int{1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			if row.base {
				r.baseFails("//a:a_test")
			}
			parts := r.toParts(jobRun{})
			failedA := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
			failedA[BuildFailedObject] = rigFailedTargetFile("//a:a_test", "FAILED", "", "", false)
			if row.base {
				failedA[BuildFailedObject] = mustJSON(r.failureOf("//a:a_test"))
			}
			r.run(parts[0], jobRun{objects: failedA})
			other := r.partObjects(2, 0, nil)
			if row.named != nil {
				other = r.partObjects(2, 1, map[string]string{"//b:b_test": "aborted"})
			} else {
				delete(other, "testlogs/b/b_test/test.xml")
			}
			r.run(parts[1], jobRun{objects: other})
			b, stagings := r.bot()
			b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"b/b.go"}}}}
			r.stepBot(b)
			if len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun ||
				!slices.Equal(stagings.pushes[0].Named, row.named) || stagings.pushes[0].NamedOf != 1 {
				t.Fatalf("ends %v %v, pushes %+v; want one second run of %v after push 1", stagings.ended, stagings.unknown, stagings.pushes, row.named)
			}
			r.push = stagings.pushes[0]
			runs := map[int]jobRun{}
			for _, label := range row.again {
				at := slices.IndexFunc(r.plan().Parts, func(part buildPlanPart) bool { return slices.Contains(part.Targets, label) })
				if _, taken := runs[at+1]; at < 0 || taken {
					t.Fatalf("the second run's plan %+v gives %s no part of its own", r.plan(), label)
				}
				objects := r.partObjects(at+1, 3, map[string]string{label: "failed"})
				file := r.failureOf(label)
				file.Targets[0].Records = []string{label + " failed another way"}
				objects[BuildFailedObject] = mustJSON(file)
				runs[at+1] = jobRun{objects: objects}
			}
			if read := r.partsRun(runs); read.State != BuildFailed {
				t.Fatalf("second run: state %v (%s); want a failure", read.State, read.Reason)
			}
			r.stepBot(b)
			var left []int
			for _, departures := range stagings.left {
				for _, l := range departures {
					left = append(left, l.Number)
				}
			}
			if len(stagings.pushes) != 1 || !slices.Equal(stagings.ended, []StagingVerdict{row.ended}) || !slices.Equal(left, row.left) {
				t.Fatalf("pushes %+v, ends %v %v, departures %+v; want %s with the departures %v after %v failed in the second run",
					stagings.pushes, stagings.ended, stagings.unknown, stagings.left, row.ended, row.left, row.again)
			}
		})
	}
}

// TestBuildSecondRunCauseNamesTargetsInItsUnknownReason: the labels of targets that failed first in
// the second run go into the unknown reason, so that reason no longer names only members, even
// where it began with the bot's own words.
func TestBuildSecondRunCauseNamesTargetsInItsUnknownReason(t *testing.T) {
	t.Parallel()
	cause := Cause{Unknown: "failed-target file 1 names no failed target for its failed job", UnknownNamesOnlyMembers: true, UnknownJobsOnly: true,
		Targets: []CauseTarget{{Label: "//b:b_test", Status: "FAILED", Members: []int{2}}}}
	if verdict, _ := cause.Verdict(); verdict != CauseLeaves {
		t.Fatalf("verdict %v; want the fixture to make #2 leave before the second run's rule", verdict)
	}
	got := secondRunCause(cause, nil, nil)
	if verdict, _ := got.Verdict(); verdict != CauseSplits || !strings.Contains(got.Unknown, "//b:b_test") || got.UnknownNamesOnlyMembers {
		t.Fatalf("cause %+v, verdict %v; want a split whose unknown reason names //b:b_test and so does not name only members", got, verdict)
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

// TestBuildFullSecondRunWritesTheFlakyTestsOfAnOlderFirstRun: a first run that an earlier release
// recorded, with its failed-target files and no target lists, gives the failed tests of those
// files as the flaky tests of a full second run that passes them. A part that stored no
// failed-target file has only the bot's placeholder, whose statuses do not say that a test ran,
// so a target that only failed to build there is never flaky.
func TestBuildFullSecondRunWritesTheFlakyTestsOfAnOlderFirstRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		result string
		file   bool
		flaky  bool
	}{
		{name: "failed_test_in_the_file", result: "failed", file: true, flaky: true},
		{name: "build_failure_without_a_file", result: "build_failed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			failed := r.partObjects(1, 3, map[string]string{"//a:a_test": row.result})
			if row.file {
				failed[BuildFailedObject] = rigFailedTargetFile("//a:a_test", "FAILED", "", "", false)
			}
			r.recordRun(r.push, map[int]jobRun{1: {objects: failed}}, BuildFailed)
			r.jr.mu.Lock()
			for i, e := range r.jr.events {
				if e.Kind == BuildResult && e.Staging == r.s.ID && e.Push == 1 {
					parts := slices.Clone(e.FailedParts)
					for k := range parts {
						parts[k].Failed, parts[k].Blocked, parts[k].Tests = nil, nil, nil
					}
					r.jr.events[i].FailedParts = parts
				}
			}
			r.jr.mu.Unlock()
			second := StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2", Reason: PushSecondRun, NamedOf: 1}
			r.recordRun(second, nil, BuildPassed)
			flaky := r.writeFlakyTests(second)
			if want := map[bool]int{true: 1}[row.flaky]; (flaky["//a:a_test"] != "") != row.flaky || len(flaky) != want {
				t.Fatalf("flaky tests = %v; want //a:a_test flaky: %t", flaky, row.flaky)
			}
		})
	}
}

// TestBuildNamedTargetsFitTheJobCommand: the longest list of targets that a second run names keeps
// each Job's command, one environment variable (RT_CMD), under the 128 KiB that Linux allows an
// environment string, for the plan and for a part on each architecture, also beside 40 KiB of the
// deployment's Bazel options. The list goes packed, so a failure of 5000 targets of the
// repository's shape runs as a named run beside ordinary options.
func TestBuildNamedTargetsFitTheJobCommand(t *testing.T) {
	t.Parallel()
	shaped := make([]string, 5000)
	for i := range shaped {
		shaped[i] = fmt.Sprintf("//packages/envoy/internal/dispatch/package_%d/tests:package_test_shard_%d", i/7, i)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	pool := make([]string, 8000)
	for i := range pool {
		pool[i] = fmt.Sprintf("//p%016x:t_%016x_test", rng.Uint64(), rng.Uint64())
	}
	var long []string
	for len(strings.Join(long, " ")) < 40<<10 {
		long = append(long, fmt.Sprintf("--test_env=MERGE_BOT_OPTION_%05d=%s", len(long), strings.Repeat("v", 48)))
	}
	plans := func(settings BuildSettings, labels []string) bool {
		read := BuildRead{Failures: RunFailures{Jobs: []FailedJob{{Name: "part-1", Failed: labels}}}}
		return slices.Equal(secondRunPlan(read, Cause{Complete: true}, settings.namedListFits).Named, slices.Sorted(slices.Values(labels)))
	}
	for _, row := range []struct {
		name    string
		options []string
	}{
		{name: "ordinary_options", options: []string{"--config=ci", "--remote_download_minimal", "--test_output=errors", "--keep_going"}},
		{name: "40_KiB_of_options", options: long},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings := newBuildRig(t).tester.Settings
			settings.RemoteCache = "grpcs://remote-cache.example.invalid:443"
			settings.CacheCredentialHelper = "remote-cache.example.invalid=/usr/local/bin/bazel-cache-credential"
			pin := WriterPin{URL: "https://storage.googleapis.com/bucket/writer/failed-target-writer.tar.gz", SHA256: strings.Repeat("a", 64)}
			arm := WriterPin{URL: "https://storage.googleapis.com/bucket/writer/" + strings.Repeat("arm64/", 100) + "failed-target-writer.tar.gz", SHA256: strings.Repeat("b", 64)}
			settings.WriterPin = map[string]WriterPin{BuildArchNative: pin, BuildArchArm: arm}
			settings.BazelOptions = row.options
			if row.name == "ordinary_options" && !plans(settings, shaped) {
				t.Fatalf("a failure of %d targets of the repository's shape runs as a full run; want a named run", len(shaped))
			}
			named := pool[:sort.Search(len(pool)+1, func(n int) bool { return !plans(settings, pool[:n]) })-1]
			if len(named) == 0 {
				t.Fatal("no list of targets runs as a named run")
			}
			for _, arch := range []string{BuildArchNative, BuildArchArm} {
				for _, role := range []string{BuildRolePlan, BuildRolePart} {
					req := buildJobRequest{Name: "mbb-0194abcd-2-abcdef-plan", Role: role, Arch: arch, Part: 20, Parts: 20, Commit: strings.Repeat("c", 40),
						Base: strings.Repeat("b", 40), PlanJob: "mbb-0194abcd-2-abcdef-plan", Named: named, SecondRun: true}
					if size := len("RT_CMD=") + len(settings.command(req)) + 1; size >= 128<<10 {
						t.Fatalf("a named run of %d targets: a %s Job's RT_CMD on %s takes %d bytes; Linux refuses an environment string of %d bytes or more",
							len(named), role, arch, size, 128<<10)
					}
				}
			}
		})
	}
}
