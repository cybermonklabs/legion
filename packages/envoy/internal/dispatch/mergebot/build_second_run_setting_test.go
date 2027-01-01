package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func (r *buildRig) failA() {
	r.t.Helper()
	objects := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
	objects[BuildFailedObject] = rigFailedTargetFile("//a:a_test", "FAILED", "", "", false)
	if read := r.partsRun(map[int]jobRun{1: {objects: objects}}); read.State != BuildFailed {
		r.t.Fatalf("state %v (%s); want a failure", read.State, read.Reason)
	}
}

func (r *buildRig) failureOf(label string) *FailedTargetsFile {
	pkg, _, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	return &FailedTargetsFile{Version: FailedTargetsVersion, Complete: true, BazelOptions: r.tester.Settings.BazelOptions,
		Packages: []string{"", pkg}, GlobalNames: []string{"go.mod"}, GlobalSuffixes: []string{}, GlobalDirs: []string{},
		Targets: []FailedTarget{{Label: label, Status: "FAILED", Inputs: []string{pkg + "/BUILD.bazel", pkg + "/" + pkg + ".go"},
			Records: []string{label + " failed"}}}}
}

func (r *buildRig) wholeFailureOf(label string) *FailedTargetsFile {
	file := r.failureOf(label)
	file.LegDefects = &[]string{}
	return file
}

var rigBaseBuild = BuildRunRef{Staging: uuid.MustParse("01940000-0000-7000-8000-0000000000b1"), Push: 2}

func (r *buildRig) baseBuildEvents(labels ...string) (intent, result BuildEvent) {
	r.tester.Settings.BazelOptions = []string{"--config=ci"}
	base := rigBaseBuild
	intent = BuildEvent{Repo: r.s.Repo, Staging: base.Staging, Push: base.Push, Kind: BuildMainIntent,
		MainCommit: r.s.BaseSHA, MainBase: strings.Repeat("e", 40), MainTree: "base-tree"}
	result = intent
	result.Kind, result.Result, result.Bound = BuildResult, "failed", true
	for i, label := range labels {
		result.FailedParts = append(result.FailedParts, BuildFailedPart{Job: fmt.Sprintf("base-p%d", i+1), File: r.failureOf(label)})
	}
	return intent, result
}

func (r *buildRig) appendBuildEvents(events ...BuildEvent) {
	r.t.Helper()
	for _, e := range events {
		if err := r.jr.AppendBuildEvent(r.t.Context(), e); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *buildRig) baseFails(labels ...string) {
	r.t.Helper()
	intent, result := r.baseBuildEvents(labels...)
	r.appendBuildEvents(intent, result)
	r.tester.MainRunsAt = func(context.Context, string, string) ([]BuildRunRef, error) { return []BuildRunRef{rigBaseBuild}, nil }
}

func (r *buildRig) failWithFiles(labels ...string) {
	r.t.Helper()
	r.failWithEditedFiles(nil, labels...)
}

func (r *buildRig) failWithEditedFiles(edit func(label string, f *FailedTargetsFile), labels ...string) {
	r.t.Helper()
	parts := r.toParts(jobRun{})
	for i, label := range labels {
		objects := r.partObjects(i+1, 3, map[string]string{label: "failed"})
		file := r.failureOf(label)
		if edit != nil {
			edit(label, file)
		}
		objects[BuildFailedObject] = mustJSON(file)
		r.run(parts[i], jobRun{objects: objects})
	}
}

func fullSecondRun(stagings *buildStagings) bool {
	return len(stagings.ended)+len(stagings.unknown) == 0 && len(stagings.pushes) == 1 && stagings.pushes[0].Reason == PushSecondRun &&
		len(stagings.pushes[0].Named) == 0 && stagings.pushes[0].NamedOf == 1
}

// With second runs off, as DISPATCH_MERGE_BOT_SECOND_RUN leaves them by default, the bot judges
// each failed build-service run at once, as the release before second runs does, and makes no
// named push.
func TestBuildSecondRunsOffJudgeEachFailedRun(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.tester.SecondRuns = false
	r.failA()
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"other.txt"}}}}
	r.stepBot(b)
	if len(stagings.pushes) != 0 || !slices.Equal(stagings.ended, []StagingVerdict{StagingLeaves}) || len(stagings.left[0]) != 1 || stagings.left[0][0].Number != 1 {
		t.Fatalf("pushes %+v, ends %v, departures %+v; want #1 to leave by the first run's cause, with no named push", stagings.pushes, stagings.ended, stagings.left)
	}
}

func TestBuildKeepsTheFinalCauseAfterSecondRunsAreEnabled(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.tester.SecondRuns = false
	r.failA()
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"other.txt"}}}}
	stagings.failEnds = 1
	if err := r.stepBotErr(b); err == nil || len(stagings.ended) != 0 {
		t.Fatalf("step: %v, ends %v; want the verdict write to stop after the cause was recorded", err, stagings.ended)
	}
	r.tester.SecondRuns = true
	r.stepBot(b)
	if len(stagings.pushes) != 0 || !slices.Equal(stagings.ended, []StagingVerdict{StagingLeaves}) ||
		len(stagings.left[0]) != 1 || stagings.left[0][0].Number != 1 {
		t.Fatalf("pushes %+v, ends %v, departures %+v; want the recorded cause to remove #1", stagings.pushes, stagings.ended, stagings.left)
	}
}

func TestBuildLegacyFailureWithoutCompleteTargetListRunsAgain(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	event := BuildEvent{Repo: r.s.Repo, Staging: r.s.ID, Push: r.push.N, Kind: BuildResult, Result: "failed", Bound: true,
		At: r.now, TargetReportsDigest: "recorded-digest", FailedParts: []BuildFailedPart{
			{Job: "part-1", File: r.failureOf("//a:a_test")},
			{Job: "part-2", DecodeError: "the failed-target file cannot be read"},
		}}
	if err := r.jr.AppendBuildEvent(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	b, stagings := r.bot()
	r.stepBot(b)
	if !fullSecondRun(stagings) {
		t.Fatalf("ends %v %v, pushes %+v; want a full second run that covers the second part's unlisted failures", stagings.ended, stagings.unknown, stagings.pushes)
	}
}

// A worker of the release before second runs does not read a push's named targets, so on a named
// push it starts a plan Job for the full list. This release refuses that plan and runs the named
// targets again: the push stays open to the old worker's own judgment of its full run, where
// another target's failure can remove a member that the second run would keep (path 1). While old
// workers keep starting the plan first, three runs with no result end the group as
// cancelled_thrice, with every member out (path 2). Off, the bot makes no named push
// (TestBuildSecondRunsOffJudgeEachFailedRun), so neither path opens;
// DISPATCH_MERGE_BOT_SECOND_RUN stays off until no such worker runs.
func TestBuildOldWorkerPlansOnNamedPushes(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.failA()
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"other.txt"}}}}
	r.stepBot(b)
	for i := range 3 {
		if len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != i+1 || !slices.Equal(stagings.pushes[i].Named, []string{"//a:a_test"}) {
			t.Fatalf("refusal %d: ends %v %v, pushes %+v; want the named targets to run again with no verdict", i, stagings.ended, stagings.unknown, stagings.pushes)
		}
		r.push = stagings.pushes[i]
		if err := r.jr.AppendBuildEvent(t.Context(), BuildEvent{Repo: r.s.Repo, Staging: r.s.ID, Push: r.push.N, Kind: BuildJobIntent,
			Job: fmt.Sprintf("mbb-old-%d-plan", r.push.N), Role: BuildRolePlan, Arch: "amd64", Token: "old", At: r.now}); err != nil {
			t.Fatal(err)
		}
		r.stepBot(b)
	}
	if !slices.Equal(stagings.ended, []StagingVerdict{StagingCancelledThrice}) || len(stagings.pushes) != 3 {
		t.Fatalf("ends %v, pushes %+v; want the group cancelled thrice after three refused plans of old workers", stagings.ended, stagings.pushes)
	}
}

// The second run's plan intent, its journal line before its Job starts, names the base's full
// build on main that the first run's cause read, also when that build shares no failure with the
// run, and names none when the bot read none.
func TestBuildSecondRunIntentNamesTheBaseBuild(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		base  string
		named []string
		want  *BuildRunRef
	}{
		{name: "base_failure_left_out", base: "//a:a_test", named: []string{"//b:b_test"}, want: &rigBaseBuild},
		{name: "base_without_these_failures", base: "//c:c_test", named: []string{"//a:a_test", "//b:b_test"}, want: &rigBaseBuild},
		{name: "no_base_build", named: []string{"//a:a_test", "//b:b_test"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.tester.Settings.BazelOptions = []string{"--config=ci"}
			r.tester.MainRunsAt = func(context.Context, string, string) ([]BuildRunRef, error) { return nil, nil }
			if row.base != "" {
				r.baseFails(row.base)
			}
			r.failWithFiles("//a:a_test", "//b:b_test")
			b, stagings := r.bot()
			r.stepBot(b)
			if len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun || !slices.Equal(stagings.pushes[0].Named, row.named) {
				t.Fatalf("pushes %+v; want the second run of %v", stagings.pushes, row.named)
			}
			r.push = stagings.pushes[0]
			r.read()
			var intent *BuildEvent
			for _, e := range r.jr.kinds(BuildJobIntent) {
				if e.Staging == r.s.ID && e.Push == r.push.N && e.Role == BuildRolePlan {
					intent = &e
				}
			}
			if intent == nil || !slices.Equal(intent.Named, row.named) || (intent.Base == nil) != (row.want == nil) ||
				intent.Base != nil && *intent.Base != *row.want {
				t.Fatalf("second run's plan intent %+v; want named %v and base build %v", intent, row.named, row.want)
			}
		})
	}
}

// A first run whose part ends with an infrastructure mark outside the build service's exits starts
// its second run without a read of the members' changes: such a mark gives the same cause whatever
// they change, so a member read that fails does not hold the second run back.
func TestBuildSecondRunReadsNoMembersForAnInfrastructureMark(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.failWithEditedFiles(func(label string, f *FailedTargetsFile) {
		if label == "//b:b_test" {
			f.Infrastructure, f.InfrastructureExit = "the worker lost its disk", 1
		}
	}, "//a:a_test", "//b:b_test")
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{err: errors.New("GitHub answered 502")}
	if err := r.stepBotErr(b); err != nil || len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun ||
		!slices.Equal(stagings.pushes[0].Named, []string{"//a:a_test", "//b:b_test"}) {
		t.Fatalf("step: %v, pushes %+v; want the second run of both tests with no member read", err, stagings.pushes)
	}
}

// A placeholder cause that a restart finds with no second run due is completed with the base that
// the first run was compared with: a failure of the base that the cause left out stays out, also
// when the base's builds on main can no longer be listed.
func TestBuildRestartKeepsTheBaseFailuresLeftOut(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.baseFails("//a:a_test")
	r.failWithFiles("//a:a_test", "//b:b_test")
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"b/b.go"}}}}
	r.stepBot(b)
	if len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun || !slices.Equal(stagings.pushes[0].Named, []string{"//b:b_test"}) {
		t.Fatalf("pushes %+v; want the second run of //b:b_test alone", stagings.pushes)
	}
	stagings.pushes = nil
	r.tester.SecondRuns = false
	r.tester.MainRunsAt = func(context.Context, string, string) ([]BuildRunRef, error) {
		return nil, errors.New("the database connection ended before the list of full builds on main")
	}
	r.now = r.now.Add(StagingStallAfter)
	r.stepBot(b)
	if len(stagings.ended) != 1 || slices.ContainsFunc(stagings.left[0], func(l StagingLeft) bool { return l.Number == 1 }) {
		t.Fatalf("ends %v, departures %+v; want #1 kept: the base already fails //a:a_test, which the first run's cause left out", stagings.ended, stagings.left)
	}
}

// A restarted placeholder cause whose base builds cannot be read again, are gone, or no longer give
// the failures that the cause left out, gives no verdict: the bot tries again, and
// StagingStallAfter after the run's result the staging ends stalled at the judged push, with no
// member judged. No cause drops a failure that the base already has. The bot finds each such loss
// before it reads the members' changes, so a member read that keeps failing cannot hold the
// staging open.
func TestBuildRestartStallsWithoutThePinnedBase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		lost         string
		readsMembers bool
	}{
		{name: "unreadable", lost: "unreadable"},
		{name: "gone", lost: "gone"},
		{name: "changed", lost: "changed"},
		{name: "gone_beside_a_part_that_reads_members", lost: "gone", readsMembers: true},
		{name: "changed_beside_a_part_that_reads_members", lost: "changed", readsMembers: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.baseFails("//a:a_test")
			r.failWithEditedFiles(func(label string, f *FailedTargetsFile) {
				if row.readsMembers && label == "//b:b_test" {
					f.Infrastructure, f.InfrastructureExit, f.ExecutedFiles = "the build service lost the worker", 32, &[]string{"b/b.go"}
				}
			}, "//a:a_test", "//b:b_test")
			b, stagings := r.bot()
			b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"b/b.go"}}}}
			r.stepBot(b)
			if len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun || !slices.Equal(stagings.pushes[0].Named, []string{"//b:b_test"}) {
				t.Fatalf("pushes %+v; want the second run of //b:b_test alone", stagings.pushes)
			}
			stagings.pushes = nil
			r.tester.SecondRuns = false
			r.jr.mu.Lock()
			if row.lost == "unreadable" {
				r.jr.failReadOf = rigBaseBuild.Staging
			} else {
				r.jr.events = slices.DeleteFunc(r.jr.events, func(e BuildEvent) bool { return e.Staging == rigBaseBuild.Staging })
			}
			r.jr.mu.Unlock()
			if row.lost == "changed" {
				r.baseFails("//c:c_test")
			}
			if row.readsMembers {
				b.StagingGitHub = memberChanges{err: errors.New("GitHub answered 502")}
			}
			if err := r.stepBotErr(b); err == nil || len(stagings.ended)+len(stagings.unknown)+len(stagings.stalled) != 0 {
				t.Fatalf("step: %v; ends %v %v %v; want an error and no end before StagingStallAfter", err, stagings.ended, stagings.unknown, stagings.stalled)
			}
			r.now = r.now.Add(StagingStallAfter)
			if err := r.stepBotErr(b); err != nil {
				t.Fatalf("step at StagingStallAfter: %v", err)
			}
			if len(stagings.stalled) != 1 || len(stagings.ended)+len(stagings.unknown) != 0 {
				t.Fatalf("stalled %v, ends %v %v, departures %+v; want the staging stalled, with no member judged", stagings.stalled, stagings.ended, stagings.unknown, stagings.left)
			}
			if got := stagings.stalledAt[0]; got != r.s.Progress() || got.Push != r.push.N || got.SHA != r.s.SHA {
				t.Fatalf("stalled at %+v; want the judged push %d of staging commit %s (%+v)", got, r.push.N, r.s.SHA, r.s.Progress())
			}
		})
	}
}

// A first run whose only failure the base already has, beside a test with missing output, runs
// a full second run: no named test is left, and the missing output cannot be judged as a pass.
func TestBuildMissingOutputBesideOnlyBaseFailuresRunsAgain(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.baseFails("//a:a_test")
	parts := r.toParts(jobRun{})
	objects := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
	objects[BuildFailedObject] = mustJSON(r.failureOf("//a:a_test"))
	r.run(parts[0], jobRun{objects: objects})
	other := r.partObjects(2, 0, nil)
	delete(other, "testlogs/b/b_test/test.xml")
	r.run(parts[1], jobRun{objects: other})
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"b/b.go"}}}}
	r.stepBot(b)
	if !fullSecondRun(stagings) {
		t.Fatalf("ends %v %v, pushes %+v; want a full second run for the missing output of //b:b_test", stagings.ended, stagings.unknown, stagings.pushes)
	}
}

// A second run judges with the base builds that the first run's comparison read, not with the
// builds on main that the base has when the second run ends: a base failure that the comparison
// left out stays out when main no longer lists those builds. When the pinned builds can no longer
// be read, the bot tries again, and StagingStallAfter after the second run's result the staging
// ends stalled, with no member judged.
func TestBuildSecondRunReadsTheFirstRunsBase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lost bool
	}{
		{name: "main_lists_no_build_at_the_base"},
		{name: "pinned_base_gone", lost: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.baseFails("//a:a_test")
			failedA := func() map[string][]byte {
				objects := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
				objects[BuildFailedObject] = mustJSON(r.wholeFailureOf("//a:a_test"))
				return objects
			}
			parts := r.toParts(jobRun{})
			r.run(parts[0], jobRun{objects: failedA()})
			other := r.partObjects(2, 0, nil)
			delete(other, "testlogs/b/b_test/test.xml")
			r.run(parts[1], jobRun{objects: other})
			b, stagings := r.bot()
			b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"b/b.go"}}}}
			r.stepBot(b)
			if !fullSecondRun(stagings) {
				t.Fatalf("ends %v %v, pushes %+v; want a full second run for the missing output of //b:b_test", stagings.ended, stagings.unknown, stagings.pushes)
			}
			r.push = stagings.pushes[0]
			if row.lost {
				r.jr.mu.Lock()
				r.jr.events = slices.DeleteFunc(r.jr.events, func(e BuildEvent) bool { return e.Staging == rigBaseBuild.Staging })
				r.jr.mu.Unlock()
			} else {
				r.tester.MainRunsAt = func(context.Context, string, string) ([]BuildRunRef, error) { return nil, nil }
			}
			if read := r.partsRun(map[int]jobRun{1: {objects: failedA()}}); read.State != BuildFailed {
				t.Fatalf("second run: state %v (%s); want a failure", read.State, read.Reason)
			}
			if !row.lost {
				r.stepBot(b)
				if !slices.Equal(stagings.ended, []StagingVerdict{StagingLands}) || len(stagings.left[0]) != 0 {
					t.Fatalf("ends %v %v, departures %+v; want the group to land: the base that the first run compared already fails //a:a_test",
						stagings.ended, stagings.unknown, stagings.left)
				}
				return
			}
			if err := r.stepBotErr(b); err == nil || len(stagings.ended)+len(stagings.unknown)+len(stagings.stalled) != 0 {
				t.Fatalf("step: %v; ends %v %v %v; want an error and no end before StagingStallAfter", err, stagings.ended, stagings.unknown, stagings.stalled)
			}
			r.now = r.now.Add(StagingStallAfter)
			if err := r.stepBotErr(b); err != nil {
				t.Fatalf("step at StagingStallAfter: %v", err)
			}
			if len(stagings.stalled) != 1 || len(stagings.ended)+len(stagings.unknown) != 0 {
				t.Fatalf("stalled %v, ends %v %v, departures %+v; want the staging stalled, with no member judged", stagings.stalled, stagings.ended, stagings.unknown, stagings.left)
			}
		})
	}
}

// The first run's comparison reads one base build, also when the base fails none of the first
// run's failures. A second run that fails a test that this base build already fails leaves that
// failure out, as the first run would have, when main lists no build at the base by then.
func TestBuildSecondRunReadsTheBaseBuildThatTheFirstRunChose(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.baseFails("//b:b_test")
	parts := r.toParts(jobRun{})
	failedA := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
	failedA[BuildFailedObject] = mustJSON(r.failureOf("//a:a_test"))
	r.run(parts[0], jobRun{objects: failedA})
	other := r.partObjects(2, 0, nil)
	delete(other, "testlogs/b/b_test/test.xml")
	r.run(parts[1], jobRun{objects: other})
	b, stagings := r.bot()
	b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"b/b.go"}}}}
	r.stepBot(b)
	if !fullSecondRun(stagings) {
		t.Fatalf("ends %v %v, pushes %+v; want a full second run for the missing output of //b:b_test", stagings.ended, stagings.unknown, stagings.pushes)
	}
	r.push = stagings.pushes[0]
	r.tester.MainRunsAt = func(context.Context, string, string) ([]BuildRunRef, error) { return nil, nil }
	at := slices.IndexFunc(r.plan().Parts, func(part buildPlanPart) bool { return slices.Contains(part.Targets, "//b:b_test") })
	if at < 0 {
		t.Fatalf("the second run's plan %+v holds no part of //b:b_test", r.plan())
	}
	failedB := r.partObjects(at+1, 3, map[string]string{"//b:b_test": "failed"})
	failedB[BuildFailedObject] = mustJSON(r.wholeFailureOf("//b:b_test"))
	if read := r.partsRun(map[int]jobRun{at + 1: {objects: failedB}}); read.State != BuildFailed {
		t.Fatalf("second run: state %v (%s); want a failure", read.State, read.Reason)
	}
	r.stepBot(b)
	if !slices.Equal(stagings.ended, []StagingVerdict{StagingLands}) || slices.ContainsFunc(stagings.left, func(left []StagingLeft) bool { return len(left) > 0 }) {
		t.Fatalf("ends %v %v, departures %+v; want the group to land: the base build that the first run compared already fails //b:b_test",
			stagings.ended, stagings.unknown, stagings.left)
	}
}

// A first run whose comparison read no base build, because main listed none at the base or none
// with a result yet, pins none. Its second run, named or of the full list, then reads main's list,
// as a first run does, so a base failure whose result came after the first run ended is left out
// there; so does the first run's cause when second runs are turned off before its second run.
func TestBuildSecondRunReadsTheBaseThatCameAfterTheFirstRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		listed bool
		full   bool
		off    bool
	}{
		{name: "main_listed_no_build"},
		{name: "main_listed_a_build_with_no_result", listed: true},
		{name: "full_second_run", full: true},
		{name: "second_runs_turned_off", off: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			intent, result := r.baseBuildEvents("//a:a_test")
			listed := func(context.Context, string, string) ([]BuildRunRef, error) { return []BuildRunRef{rigBaseBuild}, nil }
			r.tester.MainRunsAt = func(context.Context, string, string) ([]BuildRunRef, error) { return nil, nil }
			if row.listed {
				r.appendBuildEvents(intent)
				r.tester.MainRunsAt = listed
			}
			parts := r.toParts(jobRun{})
			failedA := r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})
			failedA[BuildFailedObject] = mustJSON(r.wholeFailureOf("//a:a_test"))
			r.run(parts[0], jobRun{objects: failedA})
			other := r.partObjects(2, 0, nil)
			if row.full {
				delete(other, "testlogs/b/b_test/test.xml")
			}
			r.run(parts[1], jobRun{objects: other})
			b, stagings := r.bot()
			b.StagingGitHub = memberChanges{changes: map[int]MemberChange{1: {Number: 1, Files: []string{"a/a.go"}}, 2: {Number: 2, Files: []string{"b/b.go"}}}}
			r.stepBot(b)
			if row.full && !fullSecondRun(stagings) ||
				!row.full && (len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != 1 || !slices.Equal(stagings.pushes[0].Named, []string{"//a:a_test"})) {
				t.Fatalf("ends %v %v, pushes %+v; want a second run of //a:a_test, of the full list: %t", stagings.ended, stagings.unknown, stagings.pushes, row.full)
			}
			if row.listed {
				r.appendBuildEvents(result)
			} else {
				r.appendBuildEvents(intent, result)
			}
			r.tester.MainRunsAt = listed
			if row.off {
				r.tester.SecondRuns = false
			} else {
				r.push = stagings.pushes[0]
				at := slices.IndexFunc(r.plan().Parts, func(part buildPlanPart) bool { return slices.Contains(part.Targets, "//a:a_test") })
				if at < 0 {
					t.Fatalf("the second run's plan %+v holds no part of //a:a_test", r.plan())
				}
				again := r.partObjects(at+1, 3, map[string]string{"//a:a_test": "failed"})
				again[BuildFailedObject] = mustJSON(r.wholeFailureOf("//a:a_test"))
				if read := r.partsRun(map[int]jobRun{at + 1: {objects: again}}); read.State != BuildFailed {
					t.Fatalf("second run: state %v (%s); want a failure", read.State, read.Reason)
				}
			}
			r.stepBot(b)
			if !slices.Equal(stagings.ended, []StagingVerdict{StagingLands}) || slices.ContainsFunc(stagings.left, func(left []StagingLeft) bool { return len(left) > 0 }) {
				t.Fatalf("ends %v %v, departures %+v; want the group to land: the base's full build, read after the first run, already fails //a:a_test",
					stagings.ended, stagings.unknown, stagings.left)
			}
		})
	}
}

// A failed first run that an earlier release recorded with one missing output, and no list of
// them, runs a full second run: the record cannot say which other tests lack output, also when the one
// it names is a failed test that the second run would cover.
func TestBuildLegacyMissingOutputRunsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, missing string
		part          int
	}{
		{name: "outside_the_second_run", missing: "//b:b_test", part: 2},
		{name: "in_the_second_run", missing: "//a:a_test", part: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			runs := map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}, 2: {objects: r.partObjects(2, 0, nil)}}
			pkg := row.missing[2:3]
			delete(runs[row.part].objects, "testlogs/"+pkg+"/"+pkg+"_test/test.xml")
			read := r.partsRun(runs)
			if read.State != BuildFailed {
				t.Fatalf("state %v (%s); want a failure", read.State, read.Reason)
			}
			read = read.forDecision()
			if read.MissingTestOutput != row.missing || !slices.Equal(read.MissingTestOutputs, []string{row.missing}) {
				t.Fatalf("missing outputs %q %v; want %s alone", read.MissingTestOutput, read.MissingTestOutputs, row.missing)
			}
			read.MissingTestOutputs = nil
			if err := r.tester.recordBuildResult(t.Context(), r.s, r.push.N, read, r.now, false); err != nil {
				t.Fatal(err)
			}
			b, stagings := r.bot()
			r.stepBot(b)
			if !fullSecondRun(stagings) {
				t.Fatalf("ends %v %v, pushes %+v; want a full second run for a result that does not list its missing outputs", stagings.ended, stagings.unknown, stagings.pushes)
			}
		})
	}
}
