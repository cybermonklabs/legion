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
		r.push = namedSecondRun(named...)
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
			if !slices.Equal(NamedTargetsForTest(t, command), []string{"//a:a_test", "//r:arm_only_test"}) {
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

	t.Run("bot_waits_for_the_arm_job", func(t *testing.T) {
		t.Parallel()
		r := newNamedRig(t)
		r.s.Pushes = []StagingPush{{N: 1, Ref: "automation/merge-bot-build/x/1"}}
		parts := r.toParts(jobRun{})
		arm := slices.IndexFunc(parts, func(name string) bool { return r.jobEvent(name, BuildJobIntent).Arch == BuildArchArm })
		if len(parts) != 3 || arm != len(parts)-1 {
			t.Fatalf("part Jobs %v, Arm part at %d; want three parts with the Arm part last", parts, arm)
		}
		b, stagings := r.bot()
		stepOpen := func(ended string) {
			t.Helper()
			r.stepBot(b)
			if results := r.jr.kinds(BuildResult); len(results) != 0 || len(stagings.ended)+len(stagings.unknown)+len(stagings.pushes) != 0 {
				t.Fatalf("after %s ended: results %+v, ends %v %v, pushes %+v; want no result and no decision while the Arm Job runs",
					ended, results, stagings.ended, stagings.unknown, stagings.pushes)
			}
		}
		stepOpen(r.jobsOf(BuildRolePlan)[0])
		for i, name := range parts[:arm] {
			failed, exit := map[string]string{}, 0
			if i == 0 {
				failed["//a:a_test"], exit = "failed", 3
			}
			r.run(name, jobRun{objects: r.partObjects(i+1, exit, failed)})
			stepOpen(name)
		}
		r.run(parts[arm], jobRun{objects: r.partObjects(arm+1, 0, nil)})
		r.stepBot(b)
		results := r.jr.kinds(BuildResult)
		if len(results) != 1 || results[0].Push != r.push.N || results[0].Result != "failed" || len(results[0].FailedParts) != 1 ||
			!slices.Equal(results[0].FailedParts[0].Failed, []string{"//a:a_test"}) {
			t.Fatalf("results %+v; want the bot's one failed result of //a:a_test once the Arm Job ended", results)
		}
		if len(r.publications) != 1 || results[0].TargetReportsDigest != r.publications[0].digest {
			t.Fatalf("result %+v, publications %+v; want the bot's one publication bound to its result", results[0], r.publications)
		}
		if len(stagings.ended)+len(stagings.unknown) != 1 || len(stagings.pushes) != 0 {
			t.Fatalf("ends %v %v, pushes %+v; want the second run judged once when its last Job ended", stagings.ended, stagings.unknown, stagings.pushes)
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
		r.push = stagings.pushes[0]
		r.read()
		again, err := r.jr.BuildEvents(t.Context(), r.s.Repo, r.s.ID, r.push.N)
		if err != nil {
			t.Fatal(err)
		}
		if at := slices.IndexFunc(again, func(e BuildEvent) bool { return e.Kind == BuildJobIntent && e.Role == BuildRolePlan }); at < 0 ||
			!slices.Equal(again[at].Named, named) || again[at].Commit != r.s.SHA {
			t.Fatalf("push %d journal = %+v; want its plan Job's intent with %v at %s", r.push.N, again, named, r.s.SHA)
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

// A result recorded before results kept their failed targets replays with its accepted
// failed-target file and no target lists, so it is unlisted.
func TestBuildReplaysAnOlderResultAsUnlisted(t *testing.T) {
	t.Parallel()
	file := &FailedTargetsFile{Version: FailedTargetsVersion, Targets: []FailedTarget{
		{Label: "//a:a_test", Status: "FAILED"}, {Label: "//b:b_test", Status: "PASSED"}, {Label: "//c:c_test", Status: "FAILED_TO_BUILD"},
		{Label: "//d:d_test", Status: "ABORTED"},
	}}
	read, ok := replayResult([]BuildEvent{{Kind: BuildResult, Result: "failed", FailedParts: []BuildFailedPart{{Job: "part-1", File: file}}}})
	if !ok || !read.Unlisted || len(read.Failures.Jobs) != 1 || read.Failures.Jobs[0].Evidence.File == nil ||
		read.Failures.Jobs[0].Failed != nil || read.Failures.Jobs[0].Blocked != nil || read.Failures.Jobs[0].Tests != nil {
		t.Fatalf("replayed = %+v, %t; want an unlisted result with the file and no target lists", read, ok)
	}
}

// A second run takes only a result of its own plan: a plan Job that a release before named runs
// started for the full list, or for another list or commit, or a result with no plan Job's intent,
// gives the push no result, and the second run runs again with the same list. A second run of the
// full list refuses a plan Job that names no commit, as a release before second runs starts it.
func TestBuildNamedRunTakesOnlyItsOwnPlan(t *testing.T) {
	t.Parallel()
	named := []string{"//a:a_test"}
	second := namedSecondRun(named...)
	runsAgain := func(t *testing.T, r *buildRig, second StagingPush) {
		t.Helper()
		r.push = second
		b, stagings := r.bot()
		stagings.pushes = []StagingPush{second}
		r.stepBot(b)
		if len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != 2 || stagings.pushes[1].Reason != PushRunsAgain ||
			!slices.Equal(stagings.pushes[1].Named, second.Named) || stagings.pushes[1].NamedOf != second.NamedOf {
			t.Fatalf("ends %v %v, pushes %+v; want the foreign plan refused and the second run of %v to run again",
				stagings.ended, stagings.unknown, stagings.pushes, second.Named)
		}
	}
	fullPlanRig := func(t *testing.T) *buildRig {
		t.Helper()
		r := newBuildRig(t)
		r.s.Pushes = []StagingPush{r.push}
		r.push = StagingPush{N: second.N, Ref: second.Ref, Reason: second.Reason}
		return r
	}
	t.Run("full_plan_result", func(t *testing.T) {
		t.Parallel()
		r := fullPlanRig(t)
		read := r.partsRun(map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}})
		if read.State != BuildFailed {
			t.Fatalf("the full run under the named push: state %v (%s); want a failure", read.State, read.Reason)
		}
		if err := r.tester.recordBuildResult(t.Context(), r.s, second.N, read.forDecision(), r.now, false); err != nil {
			t.Fatal(err)
		}
		runsAgain(t, r, second)
	})
	t.Run("full_plan_running", func(t *testing.T) {
		t.Parallel()
		r := fullPlanRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		runsAgain(t, r, second)
		name := r.jobName(plan)
		r.mgr.mu.Lock()
		deleted := slices.ContainsFunc(r.mgr.deletes, func(d string) bool { return strings.HasPrefix(d, name+"/") })
		r.mgr.mu.Unlock()
		if !deleted {
			t.Fatalf("the full plan Job %s was not deleted when its named push refused it", name)
		}
	})
	t.Run("full_plan_running_cleanup_fails", func(t *testing.T) {
		t.Parallel()
		r := fullPlanRig(t)
		r.read()
		r.mgr.mu.Lock()
		r.mgr.getError = errors.New("the manager's API server is unreachable")
		r.mgr.mu.Unlock()
		b, _ := r.bot()
		r.now = r.now.Add(time.Second)
		if _, err := b.stepTester(context.Background(), r.s, second, r.now, &causeCache{}); err == nil {
			t.Fatal("step: no error; want the failed cleanup read of the full plan Job")
		}
		r.now = r.now.Add(r.tester.Settings.EndGrace)
		runsAgain(t, r, second)
	})
	full := StagingPush{N: second.N, Ref: second.Ref, Reason: PushSecondRun, NamedOf: second.NamedOf}
	for _, tc := range []struct {
		name, commit, want string
		push               StagingPush
		intent             bool
	}{
		{name: "named_plan_of_another_commit", commit: strings.Repeat("e", 40), want: "was started for commit", push: second, intent: true},
		{name: "result_without_a_plan_intent", want: "no plan Job's intent names its targets and commit", push: second},
		{name: "full_second_run_plan_of_an_earlier_release", want: "was started for commit", push: full, intent: true},
		{name: "full_second_run_plan_of_another_commit", commit: strings.Repeat("e", 40), want: "was started for commit", push: full, intent: true},
		{name: "full_second_run_result_without_a_plan_intent", want: "no plan Job's intent names its targets and commit", push: full},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.s.Pushes = []StagingPush{r.push}
			var events []BuildEvent
			if tc.intent {
				events = append(events, BuildEvent{Kind: BuildJobIntent, Job: "mbb-other-2-plan", Role: BuildRolePlan, Arch: "amd64", Token: "other",
					Named: tc.push.Named, Commit: tc.commit})
			}
			events = append(events, BuildEvent{Kind: BuildResult, Result: "passed", TargetReportsDigest: "recorded-digest"})
			for _, e := range events {
				e.Repo, e.Staging, e.Push, e.At = r.s.Repo, r.s.ID, tc.push.N, r.now
				if err := r.jr.AppendBuildEvent(t.Context(), e); err != nil {
					t.Fatal(err)
				}
			}
			r.push = tc.push
			wantNoResult(t, r.read(), tc.want)
			runsAgain(t, r, tc.push)
		})
	}
}

func TestBuildNamedRunJudgesTheFirstRecordedResult(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.push = namedSecondRun("//a:a_test")
	if read := r.partsRun(nil); read.State != BuildPassed {
		t.Fatalf("read = %+v; want passing evidence from this worker", read)
	}
	r.tester.PublishTargetReports = func(ctx context.Context, repo, _, _ string, _ []byte) error {
		return r.jr.AppendBuildEvent(ctx, BuildEvent{Repo: repo, Staging: r.s.ID, Push: r.push.N,
			Kind: BuildResult, Result: "none", Reason: "another worker lost a Job", At: r.now})
	}
	b, stagings := r.bot()
	r.stepBot(b)
	if len(stagings.ended) != 0 || len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushRunsAgain ||
		!slices.Equal(stagings.pushes[0].Named, []string{"//a:a_test"}) {
		t.Fatalf("ends %v, pushes %+v; want the named run repeated after the first recorded result gave none", stagings.ended, stagings.pushes)
	}
}

// A full run that follows a second run is judged: R5 runs a group's failed tests once more only
// once, also when the second run itself ran again in full.
func TestBuildNoSecondRunAfterASecondRun(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.s.Pushes = []StagingPush{r.push}
	second := namedSecondRun("//a:a_test")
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
	t.Run("no_member_named", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.failA()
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
		r.finishSecondRun(b, stagings, r.failA, "//a:a_test")
		if !slices.Equal(stagings.ended, []StagingVerdict{StagingLeaves}) || len(stagings.left[0]) != 1 || stagings.left[0][0].Number != 1 || reads == 0 {
			t.Fatalf("ends %v, departures %+v, member reads %d; want #1 to leave by the second run's cause", stagings.ended, stagings.left, reads)
		}
	})
	t.Run("prior_unknown_read_fails", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.s.Members = r.s.Members[:1]
		r.failA()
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
	t.Run("restart_before_the_push_with_a_member_not_ready", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.failA()
		b, stagings := r.bot()
		reads := 0
		b.StagingGitHub = memberChanges{changes: map[int]MemberChange{
			1: {Number: 1, Files: []string{"a/a.go"}},
			2: {Number: 2, Files: []string{"other.txt"}},
		}, reads: &reads}
		r.stepBot(b)
		if len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun || reads != 0 {
			t.Fatalf("pushes %+v, member reads %d; want the second run started with no member read", stagings.pushes, reads)
		}
		stagings.pushes = nil
		r.draftInWindow(b, 2)
		r.stepBot(b)
		if len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun ||
			!slices.Equal(stagings.pushes[0].Named, []string{"//a:a_test"}) || reads != 0 {
			t.Fatalf("ends %v %v, pushes %+v, member reads %d; want the second run started again, also with #2 not ready",
				stagings.ended, stagings.unknown, stagings.pushes, reads)
		}
	})
}

// A first run whose failed tests would run once more, beside a test with missing output outside
// them, runs a full second run: a passing run of the named tests alone cannot stand for the
// missing output.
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
	if !fullSecondRun(stagings) {
		t.Fatalf("ends %v %v, pushes %+v; want a full second run for the missing output of //b:b_test", stagings.ended, stagings.unknown, stagings.pushes)
	}
}

// A run with missing output of two failed tests, one of them a failure that the base already has,
// runs a full second run: the base's failure leaves the second run, and its missing output must not
// leave with it, also when the missing output first in target order is of the other test, which
// the second run covers.
func TestBuildMissingOutputOfABaseFailureRunsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, base string
	}{
		{name: "base_failure_first", base: "//a:a_test"},
		{name: "base_failure_second", base: "//b:b_test"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.baseFails(row.base)
			parts := r.toParts(jobRun{})
			for i, label := range []string{"//a:a_test", "//b:b_test"} {
				pkg := label[2:3]
				objects := r.partObjects(i+1, 3, map[string]string{label: "failed"})
				delete(objects, "testlogs/"+pkg+"/"+pkg+"_test/test.xml")
				objects[BuildFailedObject] = mustJSON(r.failureOf(label))
				r.run(parts[i], jobRun{objects: objects})
			}
			b, stagings := r.bot()
			b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"b/b.go"}}, 2: {Number: 2, Files: []string{"other.txt"}}}}
			r.stepBot(b)
			var missing []string
			for _, e := range r.jr.kinds(BuildResult) {
				if e.Staging == r.s.ID && e.Push == 1 {
					missing = e.MissingTestOutputs
				}
			}
			if !slices.Equal(missing, []string{"//a:a_test", "//b:b_test"}) {
				t.Fatalf("the first run's result lists missing outputs %v; want //a:a_test, then //b:b_test", missing)
			}
			omitted := false
			for _, e := range r.jr.kinds(BuildEvidence) {
				if e.Staging == r.s.ID && e.Push == 1 && e.BaseComparison != nil {
					omitted = slices.ContainsFunc(e.BaseComparison.Omitted, func(o OmittedTarget) bool { return o.Label == row.base })
				}
			}
			if !omitted {
				t.Fatalf("the first run's comparison does not leave out %s, the base's failure: %+v", row.base, r.jr.kinds(BuildEvidence))
			}
			if !fullSecondRun(stagings) {
				t.Fatalf("ends %v %v, pushes %+v; want a full second run for the missing output of %s", stagings.ended, stagings.unknown, stagings.pushes, row.base)
			}
		})
	}
}

// A base whose full builds on main cannot be read gives no decision: the step fails, and no second
// run starts with a failure that the base may already have. A read that still fails
// StagingStallAfter after the result gives way: the second run starts with every failed test.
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
	r.now = r.now.Add(StagingStallAfter - 2*time.Second)
	if _, err := b.stepTester(context.Background(), r.s, r.push, r.now, &causeCache{}); err == nil || len(stagings.pushes) != 0 {
		t.Fatalf("step: %v, pushes %+v; want the step to fail again within %s of the result", err, stagings.pushes, StagingStallAfter)
	}
	r.now = r.now.Add(2 * time.Second)
	if _, err := b.stepTester(context.Background(), r.s, r.push, r.now, &causeCache{}); err != nil ||
		len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun || !slices.Equal(stagings.pushes[0].Named, []string{"//a:a_test"}) {
		t.Fatalf("step: %v, pushes %+v; want the second run of //a:a_test once the base stayed unread for %s", err, stagings.pushes, StagingStallAfter)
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

func (f *flakyRecords) PendingGitHubMainFailureRecords(context.Context, string, int) ([]MainFailureBatch, error) {
	return nil, nil
}

func (f *flakyRecords) RecordMainFailures(_ context.Context, _ string, batch MainFailureBatch, failures map[string]string) error {
	if !batch.Flaky {
		return errors.New("a flaky batch wrote failures of main")
	}
	f.flaky = maps.Clone(failures)
	return nil
}

func (f *flakyRecords) AcknowledgeMainFailureRecord(_ context.Context, _ string, batch MainFailureBatch) error {
	if !batch.Flaky {
		return errors.New("a flaky batch acknowledged a record of failures of main")
	}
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

func namedSecondRun(named ...string) StagingPush {
	return StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2", Reason: PushSecondRun, Named: named, NamedOf: 1}
}

func (r *buildRig) writeFlakyTests(second StagingPush) map[string]string {
	r.t.Helper()
	records := &flakyRecords{memJournal: r.jr}
	b := &Bot{BuildTester: r.tester}
	batch := MainFailureBatch{Run: BuildRunRef{Staging: r.s.ID, Push: second.N}, Commit: r.s.SHA, Tree: r.s.Tree, Flaky: true,
		FirstRun: second.NamedOf, BaseSHA: r.s.BaseSHA, Named: second.Named}
	if err := b.writeMainFailureBatch(r.t.Context(), records, r.s.Repo, batch); err != nil {
		r.t.Fatal(err)
	}
	if records.acks != 1 {
		r.t.Fatalf("the flaky batch was acknowledged %d times; want once", records.acks)
	}
	return records.flaky
}

// A flaky test is a test that failed a test attempt in the first run and passed in its second
// run, also when it failed to build in another configuration of that run. A test that Bazel
// aborted before it ran, a test that failed to build, or a test that passed in one configuration
// and halted before testing in another runs in the second run, but its pass there is no flake: no
// attempt of it failed. A build target that is not a test is never a flaky test.
func TestBuildFlakyTestsAreFailedTestsThatPassed(t *testing.T) {
	t.Parallel()
	const generated, unbuilt, halted, split = "//g:gen", "//h:h_test", "//i:i_test", "//j:j_test"
	r := newBuildRig(t)
	r.targets = append(r.targets, buildTarget{Label: generated}, buildTarget{Label: unbuilt, Test: true}, buildTarget{Label: halted, Test: true},
		buildTarget{Label: split, Test: true})
	r.recordRun(r.push, map[int]jobRun{
		1: {objects: r.partObjects(1, 1, map[string]string{"//a:a_test": "failed", generated: "build_failed", halted: "halted", split: "failed_beside_build_failed"})},
		2: {objects: r.partObjects(2, 1, map[string]string{"//b:b_test": "aborted", unbuilt: "build_failed", split: "failed_beside_build_failed"})},
	}, BuildFailed)
	second := namedSecondRun("//a:a_test", "//b:b_test", generated, unbuilt, halted, split)
	r.recordRun(second, nil, BuildPassed)
	if flaky := r.writeFlakyTests(second); !slices.Equal(slices.Sorted(maps.Keys(flaky)), []string{"//a:a_test", split}) {
		t.Fatalf("flaky tests = %v; want //a:a_test and %s", flaky, split)
	}
}

func TestBuildFlakyTestSurvivesMissingOutputOfAnotherTest(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.recordRun(r.push, map[int]jobRun{
		1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})},
		2: {objects: r.partObjects(2, 3, map[string]string{"//b:b_test": "failed"})},
	}, BuildFailed)
	second := namedSecondRun("//a:a_test", "//b:b_test")
	r.push = second
	red := r.partObjects(2, 3, map[string]string{"//b:b_test": "failed"})
	delete(red, "testlogs/b/b_test/test.xml")
	r.recordRun(second, map[int]jobRun{2: {objects: red}}, BuildFailed)
	if flaky := r.writeFlakyTests(second); len(flaky) != 1 || flaky["//a:a_test"] == "" {
		t.Fatalf("flaky tests = %v; want //a:a_test, which passed with complete output", flaky)
	}
}

func TestBuildFlakyTestTimedOutInTheFirstRun(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.recordRun(r.push, map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "timeout"})}}, BuildFailed)
	second := namedSecondRun("//a:a_test")
	r.recordRun(second, nil, BuildPassed)
	if flaky := r.writeFlakyTests(second); len(flaky) != 1 || flaky["//a:a_test"] == "" {
		t.Fatalf("flaky tests = %v; want //a:a_test, whose first-run attempt timed out", flaky)
	}
}

// A flaky test needs a pass of the second run's own plan: a result of a plan Job that a release
// before named runs started for the full list under the named push writes no flaky test.
func TestBuildFlakyTestsNeedTheSecondRunsOwnPlan(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.recordRun(r.push, map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}}, BuildFailed)
	second := namedSecondRun("//a:a_test")
	r.recordRun(StagingPush{N: second.N, Ref: second.Ref, Reason: second.Reason}, nil, BuildPassed)
	if flaky := r.writeFlakyTests(second); len(flaky) != 0 {
		t.Fatalf("flaky tests = %v from a full plan under the named push; want none", flaky)
	}
}

// TestBuildFlakyTestLinkIsTheFirstRunsObject checks that the flake links to its evidence even
// when the first run uploaded an unreadable failed-target file and the bucket later changed.
func TestBuildFlakyTestLinkIsTheFirstRunsObject(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	first := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
	first[BuildFailedObject] = []byte("unreadable failed-target file")
	r.recordRun(r.push, map[int]jobRun{1: {objects: first}}, BuildFailed)
	second := namedSecondRun("//a:a_test")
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
