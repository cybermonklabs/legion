package mergebot

import (
	"slices"
	"strings"
	"testing"
)

// A named-test run (t-named-test-run) tests only its named targets at its staging's commit. The
// plan Job's intent names the targets and the commit before the Job starts, every Job's command
// carries the list, and the run's result follows the end of its Jobs. A plan that tests another
// list is refused.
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
		parts := r.toParts(jobRun{})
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
	}}
	read, ok := replayResult([]BuildEvent{{Kind: BuildResult, Result: "failed", Bound: true, FailedParts: []BuildFailedPart{{Job: "part-1", File: file}}}})
	if !ok || len(read.Failures.Jobs) != 1 || !slices.Equal(read.Failures.Jobs[0].Failed, []string{"//a:a_test", "//c:c_test"}) {
		t.Fatalf("replayed = %+v, %t; want the failed targets of the file", read, ok)
	}
}
