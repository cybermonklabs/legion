package mergebot

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// A named-test run tests only its named targets at its staging's commit. The plan Job's intent
// names the targets and the commit before the Job starts, every Job's command carries the list,
// and the run's result follows the end of its Jobs. A plan that tests another list is refused.
func TestBuildNamedRunTestsOnlyTheNamedTargets(t *testing.T) {
	t.Parallel()
	named := []string{"//a:a_test", "//r:arm_only_test"}
	newNamedRig := func(t *testing.T) *buildRig {
		t.Helper()
		r := newBuildRig(t)
		r.armPart()
		r.targets = append(r.targets, buildTarget{Label: "//c:c_test", Test: true})
		r.push = StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2", Reason: PushSecondRun, Named: named, NamedOf: 1}
		return r
	}

	t.Run("two_named_tests", func(t *testing.T) {
		t.Parallel()
		r := newNamedRig(t)
		creates := 0
		r.mgr.beforeCreate = func() {
			creates++
			events, err := r.jr.BuildEvents(t.Context(), r.s.Repo, r.s.ID, r.push.N)
			if err != nil {
				t.Error(err)
				return
			}
			intents, created := 0, 0
			for _, e := range events {
				switch {
				case e.Kind == BuildJobIntent && slices.Equal(e.Named, named) && e.Commit == r.s.SHA:
					intents++
				case e.Kind == BuildJobCreated:
					created++
				}
			}
			if intents != created+1 {
				t.Errorf("at create %d the journal holds %d intents of %v at %s and %d creates; want the Job's intent journaled before its create",
					creates, intents, named, r.s.SHA, created)
			}
		}
		parts := r.toParts(jobRun{})
		if creates != 1+len(parts) {
			t.Fatalf("the manager saw %d creates; want the plan Job and %d part Jobs", creates, len(parts))
		}
		plan := r.jobsOf(BuildRolePlan)[0]
		events, err := r.jr.BuildEvents(t.Context(), r.s.Repo, r.s.ID, r.push.N)
		if err != nil {
			t.Fatal(err)
		}
		intent := slices.IndexFunc(events, func(e BuildEvent) bool { return e.Kind == BuildJobIntent && e.Job == plan })
		created := slices.IndexFunc(events, func(e BuildEvent) bool { return e.Kind == BuildJobCreated && e.Job == plan })
		if intent < 0 || created < intent || !slices.Equal(events[intent].Named, named) || events[intent].Commit != r.s.SHA {
			t.Fatalf("journal = %+v; want the plan Job's intent with %v at %s before its create", events, named, r.s.SHA)
		}
		for _, job := range append([]string{plan}, parts...) {
			_, command := BuildPlanCheckoutForTest(t, r.tester, r.jobName(job))
			if !strings.Contains(command, "\nMB_TARGETS='//a:a_test //r:arm_only_test'\n") {
				t.Fatalf("the command of %s does not name the two tests:\n%s", job, command)
			}
		}
		for i, name := range parts {
			results, exit := map[string]string{}, 0
			if i == 0 {
				results["//a:a_test"], exit = "failed", 3
			}
			r.run(name, jobRun{objects: r.partObjects(i+1, exit, results)})
			if i == 0 {
				if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildResult)) != 0 {
					t.Fatalf("read = %+v after part 1 alone ended; want no result before the last Job ends", read)
				}
			}
		}
		read := r.read()
		if read.State != BuildFailed || len(read.Failures.Jobs) != 1 || !slices.Equal(read.Failures.Jobs[0].Failed, []string{"//a:a_test"}) {
			t.Fatalf("read = %+v; want a failure of //a:a_test alone", read)
		}
		var reported []string
		if read.TargetReports != nil {
			for _, report := range read.TargetReports.Reports {
				reported = append(reported, report.Target)
			}
		}
		if slices.Sort(reported); !slices.Equal(reported, named) {
			t.Fatalf("reported targets = %v; want only %v", reported, named)
		}
		if err := r.tester.recordBuildResult(t.Context(), r.s, r.push.N, read.forDecision(), r.now, false); err != nil {
			t.Fatal(err)
		}
		events, err = r.jr.BuildEvents(t.Context(), r.s.Repo, r.s.ID, r.push.N)
		if err != nil {
			t.Fatal(err)
		}
		result := slices.IndexFunc(events, func(e BuildEvent) bool { return e.Kind == BuildResult })
		lastCreate := -1
		for i, e := range events {
			if e.Kind == BuildJobCreated {
				lastCreate = i
			}
		}
		if result < 0 || result < lastCreate || len(events[result].FailedParts) != 1 ||
			!slices.Equal(events[result].FailedParts[0].Failed, []string{"//a:a_test"}) {
			t.Fatalf("journal = %+v; want the result after every Job, with the failed part's target", events)
		}
		replayed, ok := replayResult(events)
		if !ok || len(replayed.Failures.Jobs) != 1 || !slices.Equal(replayed.Failures.Jobs[0].Failed, []string{"//a:a_test"}) {
			t.Fatalf("replayed result = %+v, %t; want the failed target back", replayed, ok)
		}
	})

	t.Run("restart_between_intent_and_create", func(t *testing.T) {
		t.Parallel()
		r := newNamedRig(t)
		crash := errors.New("the bot stopped between the plan Job's intent and its create")
		r.mgr.beforeCreate = func() { panic(crash) }
		func() {
			defer func() {
				if recovered := recover(); recovered != crash {
					t.Fatalf("recovered %v; want the stop before the create", recovered)
				}
			}()
			r.read()
		}()
		r.mgr.beforeCreate = nil
		events, err := r.jr.BuildEvents(t.Context(), r.s.Repo, r.s.ID, r.push.N)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0].Kind != BuildJobIntent || events[0].Role != BuildRolePlan ||
			!slices.Equal(events[0].Named, named) || events[0].Commit != r.s.SHA {
			t.Fatalf("journal = %+v; want the plan Job's intent alone, with %v at %s", events, named, r.s.SHA)
		}
		r.restart(nil)
		wantNoResult(t, r.readStill(), "the create's outcome is unknown")
		r.s.Pushes = []StagingPush{{N: 1, Ref: "automation/merge-bot-build/x/1"}}
		b, stagings := r.bot()
		r.stepBot(b)
		if len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushRunsAgain ||
			!slices.Equal(stagings.pushes[0].Named, named) || stagings.pushes[0].NamedOf != r.push.NamedOf {
			t.Fatalf("ends %v %v, pushes %+v; want the lost named run to run again with %v of push %d",
				stagings.ended, stagings.unknown, stagings.pushes, named, r.push.NamedOf)
		}
	})

	for _, tc := range []struct {
		name    string
		planned []string
		want    string
	}{
		{"plan_adds_a_target", append(slices.Clone(named), "//c:c_test"), "the plan lists //c:c_test, which is not a named target"},
		{"plan_leaves_out_a_named_target", named[:1], "the plan leaves out the named target //r:arm_only_test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNamedRig(t)
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.push.Named = tc.planned
			r.run(plan, jobRun{objects: r.planObjects()})
			r.push.Named = named
			wantNoResult(t, r.read(), "the plan is inconsistent: "+tc.want)
			if len(r.jobsOf(BuildRolePart)) != 0 {
				t.Fatalf("part Jobs %v started after a plan of another list", r.jobsOf(BuildRolePart))
			}
		})
	}
}

// A result recorded before results kept their failed targets replays them from the accepted
// failed-target file.
func TestBuildReplaysFailedTargetsFromAnOlderResult(t *testing.T) {
	t.Parallel()
	file := &FailedTargetsFile{Version: FailedTargetsVersion, Targets: []FailedTarget{
		{Label: "//a:a_test", Status: "FAILED"}, {Label: "//b:b_test", Status: "PASSED"}, {Label: "//c:c_test", Status: "FAILED_TO_BUILD"},
		{Label: "//d:d_test", Status: "ABORTED"},
	}}
	read, ok := replayResult([]BuildEvent{{Kind: BuildResult, Result: "failed", Bound: true, FailedParts: []BuildFailedPart{{Job: "part-1", File: file}}}})
	if !ok || len(read.Failures.Jobs) != 1 || !slices.Equal(read.Failures.Jobs[0].Failed, []string{"//a:a_test", "//c:c_test"}) ||
		!slices.Equal(read.Failures.Jobs[0].Blocked, []string{"//d:d_test"}) || read.Failures.Jobs[0].Tests != nil {
		t.Fatalf("replayed = %+v, %t; want the failed and blocked targets of the file, and no known tests", read, ok)
	}
}

// A named-test run takes only a result of its own plan: a plan Job that a release before named
// runs started for the full list, or for another list or commit, gives the push no result, and
// the named run runs again with the same list.
func TestBuildNamedRunTakesOnlyItsOwnPlan(t *testing.T) {
	t.Parallel()
	named := []string{"//a:a_test"}
	second := StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2", Reason: PushSecondRun, Named: named, NamedOf: 1}
	runsAgain := func(t *testing.T, r *buildRig) {
		t.Helper()
		r.push = second
		b, stagings := r.bot()
		stagings.pushes = []StagingPush{second}
		r.stepBot(b)
		if len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != 2 || stagings.pushes[1].Reason != PushRunsAgain ||
			!slices.Equal(stagings.pushes[1].Named, named) || stagings.pushes[1].NamedOf != second.NamedOf {
			t.Fatalf("ends %v %v, pushes %+v; want the full plan refused and the named run of %v to run again",
				stagings.ended, stagings.unknown, stagings.pushes, named)
		}
	}
	t.Run("full_plan_result", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.s.Pushes = []StagingPush{r.push}
		r.push = StagingPush{N: second.N, Ref: second.Ref, Reason: second.Reason}
		read := r.partsRun(map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}})
		if read.State != BuildFailed {
			t.Fatalf("the full run under the named push: state %v (%s); want a failure", read.State, read.Reason)
		}
		if err := r.tester.recordBuildResult(t.Context(), r.s, second.N, read.forDecision(), r.now, false); err != nil {
			t.Fatal(err)
		}
		runsAgain(t, r)
	})
	t.Run("full_plan_running", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.s.Pushes = []StagingPush{r.push}
		r.push = StagingPush{N: second.N, Ref: second.Ref, Reason: second.Reason}
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		runsAgain(t, r)
		name := r.jobName(plan)
		r.mgr.mu.Lock()
		deleted := slices.ContainsFunc(r.mgr.deletes, func(d string) bool { return strings.HasPrefix(d, name+"/") })
		r.mgr.mu.Unlock()
		if !deleted {
			t.Fatalf("the full plan Job %s was not deleted when its named push refused it", name)
		}
	})
}

// A full run that follows a second run is judged: R5 runs a group's failed tests once more only
// once, also when the second run itself ran again in full.
func TestBuildNoSecondRunAfterASecondRun(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.s.Pushes = []StagingPush{r.push}
	second := StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2", Reason: PushSecondRun, Named: []string{"//a:a_test"}, NamedOf: 1}
	r.push = StagingPush{N: 3, Ref: "automation/merge-bot-build/x/3", Reason: PushRunsAgain}
	if read := r.partsRun(map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}}); read.State != BuildFailed {
		t.Fatalf("state %v (%s); want a failure", read.State, read.Reason)
	}
	b, stagings := r.bot()
	stagings.pushes = []StagingPush{second, r.push}
	r.stepBot(b)
	if len(stagings.ended)+len(stagings.unknown) != 1 || len(stagings.pushes) != 2 {
		t.Fatalf("ends %v %v, pushes %+v; want the run after the second run judged, with no third run",
			stagings.ended, stagings.unknown, stagings.pushes)
	}
}

// The first run of a failed group names no member before its second run: the bot reads no
// member's changes and no earlier unknown end, and journals only the base comparison. A read
// that fails there cannot keep the second run from starting.
func TestBuildSecondRunStartsBeforeAnyCause(t *testing.T) {
	t.Parallel()
	fail := func(r *buildRig) {
		objects := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
		objects[BuildFailedObject] = rigFailedTargetFile("//a:a_test", "FAILED", "", "", false)
		if read := r.partsRun(map[int]jobRun{1: {objects: objects}}); read.State != BuildFailed {
			r.t.Fatalf("state %v (%s); want a failure", read.State, read.Reason)
		}
	}
	t.Run("no_member_named", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		fail(r)
		b, stagings := r.bot()
		reads := 0
		b.StagingGitHub = memberChanges{changes: map[int]MemberChange{
			1: {Number: 1, Files: []string{"a/a.go"}},
			2: {Number: 2, Files: []string{"other.txt"}},
		}, reads: &reads}
		r.stepBot(b)
		for _, e := range r.jr.kinds(BuildEvidence) {
			if e.Push == 1 && e.Cause != nil && slices.ContainsFunc(e.Cause.Targets, func(target CauseTarget) bool { return len(target.Members) > 0 }) {
				t.Fatalf("the first run journaled cause %+v before its second run; want no member named", e.Cause)
			}
		}
		if reads != 0 {
			t.Fatalf("the first run read %d member changes before its second run; want none", reads)
		}
		r.finishSecondRun(b, stagings, func() { fail(r) }, "//a:a_test")
		if !slices.Equal(stagings.ended, []StagingVerdict{StagingLeaves}) || len(stagings.left[0]) != 1 || stagings.left[0][0].Number != 1 || reads == 0 {
			t.Fatalf("ends %v, departures %+v, member reads %d; want #1 to leave by the second run's cause", stagings.ended, stagings.left, reads)
		}
	})
	t.Run("prior_unknown_read_fails", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.s.Members = r.s.Members[:1]
		fail(r)
		b, stagings := r.bot()
		b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}}}
		stagings.holdErr = errors.New("the database connection ended before the read of earlier unknown ends")
		r.now = r.now.Add(time.Second)
		r.s.Pushes = []StagingPush{r.push}
		if _, err := b.stepTester(context.Background(), r.s, r.push, r.now, &causeCache{}); err != nil ||
			len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun {
			t.Fatalf("step: %v, pushes %+v; want the second run to start without the read of earlier unknown ends", err, stagings.pushes)
		}
	})
}

// A first run whose failed tests would run once more, beside a test with missing output outside
// them, runs again in full: a passing second run cannot stand for the missing output.
func TestBuildMissingOutputOutsideTheSecondRunRunsAgain(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	parts := r.toParts(jobRun{})
	r.run(parts[0], jobRun{objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})})
	other := r.partObjects(2, 0, nil)
	delete(other, "testlogs/b/b_test/test.xml")
	r.run(parts[1], jobRun{objects: other})
	b, stagings := r.bot()
	r.stepBot(b)
	if len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushRunsAgain ||
		len(stagings.pushes[0].Named) != 0 {
		t.Fatalf("ends %v %v, pushes %+v; want a full run again for the missing output of //b:b_test", stagings.ended, stagings.unknown, stagings.pushes)
	}
}

// A base whose full builds on main cannot be read gives no decision: the step fails, and no second
// run starts with a failure that the base may already have.
func TestBuildSecondRunWaitsForTheBaseRead(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.tester.MainRunsAt = func(context.Context, string, string) ([]BuildRunRef, error) {
		return nil, errors.New("the database connection ended before the list of full builds on main")
	}
	objects := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
	objects[BuildFailedObject] = mustJSON(FailedTargetsFile{Version: FailedTargetsVersion, Complete: true, Packages: []string{"", "a"},
		GlobalNames: []string{"go.mod"}, GlobalSuffixes: []string{}, GlobalDirs: []string{},
		Targets: []FailedTarget{{Label: "//a:a_test", Status: "FAILED", Inputs: []string{"a/BUILD.bazel", "a/a.go"}, Records: []string{"a.TestA failed"}}}})
	if read := r.partsRun(map[int]jobRun{1: {objects: objects}}); read.State != BuildFailed {
		t.Fatalf("state %v (%s); want a failure", read.State, read.Reason)
	}
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"other.txt"}}}}
	r.now = r.now.Add(time.Second)
	r.s.Pushes = []StagingPush{r.push}
	if _, err := b.stepTester(context.Background(), r.s, r.push, r.now, &causeCache{}); err == nil ||
		len(stagings.pushes) != 0 || len(stagings.ended)+len(stagings.unknown) != 0 {
		t.Fatalf("step: %v, pushes %+v, ends %v %v; want the step to fail and decide nothing", err, stagings.pushes, stagings.ended, stagings.unknown)
	}
}

type flakyRecords struct {
	*memJournal
	flaky map[string]string
	acks  int
}

func (f *flakyRecords) PendingMainFailureRecords(context.Context, string, int64, int) ([]MainFailureBatch, error) {
	return nil, nil
}

func (f *flakyRecords) RecordMainFailures(context.Context, Staging, int, string, map[string]string) error {
	return errors.New("a flaky batch wrote failures of main")
}

func (f *flakyRecords) AcknowledgeMainFailureRecord(context.Context, string, BuildRunRef) error {
	return errors.New("a flaky batch acknowledged a record of failures of main")
}

func (f *flakyRecords) RecordFlakyTests(_ context.Context, _ Staging, _ int, _ string, flaky map[string]string) error {
	f.flaky = maps.Clone(flaky)
	return nil
}

func (f *flakyRecords) AcknowledgeFlakyTestRecord(context.Context, string, BuildRunRef) error {
	f.acks++
	return nil
}

func (r *buildRig) recordRun(push StagingPush, runs map[int]jobRun, want BuildReadState) {
	r.t.Helper()
	r.push = push
	read := r.partsRun(runs)
	if read.State != want {
		r.t.Fatalf("push %d: state %v (%s); want %v", push.N, read.State, read.Reason, want)
	}
	if err := r.tester.recordBuildResult(r.t.Context(), r.s, push.N, read.forDecision(), r.now, false); err != nil {
		r.t.Fatal(err)
	}
}

func (r *buildRig) writeFlakyTests(second StagingPush) map[string]string {
	r.t.Helper()
	records := &flakyRecords{memJournal: r.jr}
	b := &Bot{BuildTester: r.tester}
	batch := MainFailureBatch{Run: BuildRunRef{Staging: r.s.ID, Push: second.N}, Commit: r.s.SHA, Tree: r.s.Tree, Flaky: true,
		FirstRun: second.NamedOf, BaseSHA: r.s.BaseSHA, Named: second.Named}
	if err := b.writeFlakyTestBatch(r.t.Context(), records, r.s.Repo, batch); err != nil {
		r.t.Fatal(err)
	}
	if records.acks != 1 {
		r.t.Fatalf("the flaky batch was acknowledged %d times; want once", records.acks)
	}
	return records.flaky
}

// A flaky test is a test that failed in the first run and passed in its second run. A test that
// Bazel aborted before it ran runs in the second run, but its pass there is its first result, not
// a flake; a build target that is not a test is never a flaky test.
func TestBuildFlakyTestsAreFailedTestsThatPassed(t *testing.T) {
	t.Parallel()
	const generated = "//g:gen"
	r := newBuildRig(t)
	r.targets = append(r.targets, buildTarget{Label: generated})
	r.recordRun(r.push, map[int]jobRun{
		1: {objects: r.partObjects(1, 1, map[string]string{"//a:a_test": "failed", generated: "build_failed"})},
		2: {objects: r.partObjects(2, 1, map[string]string{"//b:b_test": "aborted"})},
	}, BuildFailed)
	second := StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2", Reason: PushSecondRun,
		Named: []string{"//a:a_test", "//b:b_test", generated}, NamedOf: 1}
	r.recordRun(second, nil, BuildPassed)
	if flaky := r.writeFlakyTests(second); !slices.Equal(slices.Sorted(maps.Keys(flaky)), []string{"//a:a_test"}) {
		t.Fatalf("flaky tests = %v; want //a:a_test alone", flaky)
	}
}

// A flaky test's evidence is the first run's accepted object at the location the run wrote it,
// also after the build service's bucket changes.
func TestBuildFlakyTestLinkIsTheFirstRunsObject(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.recordRun(r.push, map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}}, BuildFailed)
	second := StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2", Reason: PushSecondRun, Named: []string{"//a:a_test"}, NamedOf: 1}
	r.recordRun(second, nil, BuildPassed)
	events, err := r.jr.BuildEvents(t.Context(), r.s.Repo, r.s.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	var want string
	for _, result := range events {
		if result.Kind != BuildResult || len(result.FailedParts) != 1 {
			continue
		}
		for _, e := range events {
			if e.Kind != BuildEvidence || e.Job != result.FailedParts[0].Job {
				continue
			}
			for _, object := range e.Objects {
				if object.Name == BuildBEPObject {
					want = failedTargetObjectLink(r.tester.Settings, e.Job, object)
				}
			}
		}
	}
	if want == "" {
		t.Fatalf("the first run journaled no BEP object of its failed part: %+v", events)
	}
	r.tester.Settings.Bucket = "moved-bucket"
	if flaky := r.writeFlakyTests(second); flaky["//a:a_test"] != want {
		t.Fatalf("flaky tests = %v; want //a:a_test with the first run's object %s", flaky, want)
	}
}
