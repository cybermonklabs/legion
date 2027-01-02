package mergebot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// buildStagings is the bot's store in the build rig. Like the store's in-flight read, which gives
// a staging with its pushes, IntendPush adds each push to the rig's staging (staging), so the bot's
// count of runs that ended without a result (noResultRuns) sees the retries.
type buildStagings struct {
	StagingStore
	staging              *Staging
	ended                []StagingVerdict
	unknown              []string
	stalled              []string
	stalledAt            []StagingProgress
	pushes               []StagingPush
	pushParents          []buildPushParent
	cancels              map[string]int
	left                 [][]StagingLeft
	followers, discarded []string
	failEnds             int
	holdErr              error
}

type buildPushParent struct {
	repo    string
	staging uuid.UUID
	n       int
	run     int64
}

func (s *buildStagings) EndStaging(_ context.Context, _ string, _ uuid.UUID, _ int, _ int64, verdict StagingVerdict, left []StagingLeft, _ [][]int, _ string) (bool, error) {
	if s.failEnds > 0 {
		s.failEnds--
		return false, errors.New("the database connection ended before the commit")
	}
	s.ended = append(s.ended, verdict)
	s.left = append(s.left, left)
	if verdict != StagingPassed && verdict != StagingLands {
		s.discarded, s.followers = append(s.discarded, s.followers...), nil
	}
	return true, nil
}

func (s *buildStagings) StagingUnitHold(context.Context, string, []Member) (StagingHold, error) {
	return StagingHold{}, s.holdErr
}

func (s *buildStagings) EndUnknownStaging(_ context.Context, _ string, _ uuid.UUID, _ int, _ int64, reason string, _ bool, _ string, _ map[int]string) (bool, error) {
	s.unknown = append(s.unknown, reason)
	return true, nil
}

func (s *buildStagings) EndStalledStaging(_ context.Context, _ string, _ uuid.UUID, expected StagingProgress, reason, _ string, _ map[int]string) (bool, error) {
	s.stalled = append(s.stalled, reason)
	s.stalledAt = append(s.stalledAt, expected)
	return true, nil
}

func (s *buildStagings) ObserveCancels(_ context.Context, _ string, _ uuid.UUID, _ int, _ int64, works []string, _ []int, _ string) (map[string]int, bool, error) {
	if s.cancels == nil {
		s.cancels = map[string]int{}
	}
	for _, w := range works {
		s.cancels[w]++
	}
	return s.cancels, true, nil
}

func (s *buildStagings) IntendPush(_ context.Context, repo string, staging uuid.UUID, n int, run int64, push StagingPush) (bool, error) {
	s.pushes = append(s.pushes, push)
	s.pushParents = append(s.pushParents, buildPushParent{repo, staging, n, run})
	if s.staging != nil {
		s.staging.Pushes = append(s.staging.Pushes, push)
	}
	return true, nil
}

const buildRigWindowInput = "build-rig-window-input"

func (s *buildStagings) StagingWindowInput(context.Context, string) (string, error) {
	return buildRigWindowInput, nil
}

// RecordBuildRead keeps no stamp: the build rig's bot steps its tester directly, with no stall.
func (s *buildStagings) RecordBuildRead(context.Context, string, uuid.UUID, int) error {
	return nil
}

func (r *buildRig) bot() (*Bot, *buildStagings) {
	stagings := &buildStagings{staging: &r.s}
	b := &Bot{Modes: Modes{r.s.Repo: ModeStage}, Stagings: stagings, BuildTester: r.tester, NewStagingTester: TesterBuild}
	r.judgedWindow(b)
	return b, stagings
}

func (r *buildRig) judgedWindow(b *Bot) {
	at := r.now
	snapshot := mergewindow.Snapshot{Repo: r.s.Repo, DefaultBranch: "main", BaseSHA: r.s.BaseSHA, GitHubReadinessCompleteAt: &at}
	evaluation := mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: buildRigWindowInput}
	for _, m := range r.s.Members {
		pr := mergewindow.PullRequest{Number: m.Number, Head: m.Head, BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true}}
		mergewindowtest.SetGitHubInputs(&pr, r.s.BaseSHA)
		snapshot.PullRequests = append(snapshot.PullRequests, pr)
		evaluation.Admissions = append(evaluation.Admissions, mergewindow.Admission{Number: m.Number, Head: m.Head, Kind: mergewindow.Free})
	}
	StagingEvaluationForTest(b, r.s.Repo, snapshot, evaluation)
}

func (r *buildRig) draftInWindow(b *Bot, number int) {
	r.t.Helper()
	seen := b.latest[r.s.Repo]
	prs := slices.Clone(seen.snapshot.PullRequests)
	i := slices.IndexFunc(prs, func(pr mergewindow.PullRequest) bool { return pr.Number == number })
	if i < 0 {
		r.t.Fatalf("the window does not read #%d", number)
	}
	prs[i].Draft = true
	seen.snapshot.PullRequests = prs
	b.latest[r.s.Repo] = seen
}

// TestMergeBotBuildServiceReadsReadinessAtTheRunsEnd: a member that is not ready at a run's end
// leaves, not ready. After a failed first run it leaves at the end of the second run, which the
// others still take.
func TestMergeBotBuildServiceReadsReadinessAtTheRunsEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		end    func(r *buildRig)
		second bool
		want   StagingVerdict
	}{
		{"passed", func(r *buildRig) { r.partsRun(nil) }, false, StagingPassed},
		{"failed", func(r *buildRig) {
			r.partsRun(map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{"//a:a_test": "failed"})}})
		}, true, StagingPassed},
		{"no_result", func(r *buildRig) { r.lostRun(jobRun{end: "failed:DeadlineExceeded"}) }, false, StagingNotReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			tc.end(r)
			b, stagings := r.bot()
			r.draftInWindow(b, 1)
			r.stepBot(b)
			pushes := 0
			if tc.second {
				r.finishSecondRun(b, stagings, func() { r.partsRun(nil) }, "//a:a_test")
				pushes = 1
			}
			if !slices.Equal(stagings.ended, []StagingVerdict{tc.want}) || len(stagings.unknown) != 0 || len(stagings.pushes) != pushes || len(stagings.cancels) != 0 {
				t.Fatalf("ends %v %v, pushes %v, cancels %v; want the staging to end %s after %d further pushes", stagings.ended, stagings.unknown, stagings.pushes, stagings.cancels, tc.want, pushes)
			}
			if left := stagings.left[0]; len(left) != 1 || left[0].Number != 1 || left[0].Reason != LeftNotReady || left[0].Test != string(LeftOutDraft) {
				t.Fatalf("departures %+v; want #1 alone, not ready as a draft at the run's end", left)
			}
		})
	}
}

func (r *buildRig) stepBot(b *Bot) {
	r.t.Helper()
	if err := r.stepBotErr(b); err != nil {
		r.t.Fatalf("step: %v", err)
	}
}

func (r *buildRig) stepBotErr(b *Bot) error {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	if b.testerOf(r.s) == nil {
		r.t.Fatalf("a staging of tester %q has no tester to step it", r.s.Tester)
	}
	// The store gives the bot every push of the staging: the first, then each push the fake took.
	if stagings, ok := b.Stagings.(*buildStagings); ok {
		first := r.push
		if len(r.s.Pushes) > 0 {
			first = r.s.Pushes[0]
		}
		r.s.Pushes = append([]StagingPush{first}, stagings.pushes...)
	}
	_, err := b.stepTester(context.Background(), r.s, r.push, r.now, &causeCache{})
	return err
}

func (r *buildRig) finishSecondRun(b *Bot, stagings *buildStagings, end func(), named ...string) {
	r.t.Helper()
	if len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun ||
		!slices.Equal(stagings.pushes[0].Named, named) || stagings.pushes[0].NamedOf != r.push.N {
		r.t.Fatalf("ends %v %v, pushes %v; want one second run of %v after push %d", stagings.ended, stagings.unknown, stagings.pushes, named, r.push.N)
	}
	r.push = stagings.pushes[0]
	end()
	r.stepBot(b)
}

func (r *buildRig) lostRun(run jobRun) BuildRead {
	r.t.Helper()
	r.read()
	if run.objects == nil {
		run.objects = r.planObjects()
	}
	r.run(r.jobsOf(BuildRolePlan)[0], run)
	return r.read()
}

// A recovery stored for a push is the build-service tester's too: here an earlier build stored the
// push's lost work with no reason and no named pull requests, which the store keeps as the push's
// one recovery. The tester goes on with that recovery and reads the build service no more.
func TestMergeBotBuildServiceResumesAStoredRecovery(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.push.Cancelled, r.push.CancelReason = []string{BuildServiceWork}, PushOutsideCancel
	b, stagings := r.bot()
	r.stepBot(b)
	if plans := r.jobsOf(BuildRolePlan); len(plans) != 0 || len(stagings.ended) != 0 || stagings.cancels[BuildServiceWork] != 1 ||
		len(stagings.pushes) != 1 || stagings.pushes[0].N != r.push.N+1 || stagings.pushes[0].Reason != PushOutsideCancel {
		t.Fatalf("plans %v, ends %v, cancels %v, pushes %+v: want the stored recovery's next push and no build-service read",
			plans, stagings.ended, stagings.cancels, stagings.pushes)
	}
}

func TestMergeBotBuildServiceWitnessesTheWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		exit int
		want BuildReadState
	}{
		{name: "passed", want: BuildPassed},
		{name: "failed_test", exit: 3, want: BuildFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			if read := r.read(); read.State != BuildPending {
				t.Fatalf("after plan submission: state %v (%s), want pending", read.State, read.Reason)
			}
			plans := r.jobsOf(BuildRolePlan)
			if len(plans) != 1 {
				t.Fatalf("submitted %d plan Jobs, want one", len(plans))
			}
			r.completeServiceJob(plans[0], r.planObjects())
			read := r.read()
			parts := r.jobsOf(BuildRolePart)
			if read.State != BuildPending || len(parts) != 2 {
				t.Fatalf("after the completed plan: state %v (%s), %d part Jobs, want pending with two parts", read.State, read.Reason, len(parts))
			}
			var results map[string]string
			if tc.exit != 0 {
				results = map[string]string{"//a:a_test": "failed"}
			}
			r.completeServiceJob(parts[0], r.partObjects(1, tc.exit, results))
			if read := r.read(); read.State != BuildPending {
				t.Fatalf("with the second part still running: state %v (%s), want pending", read.State, read.Reason)
			}
			r.completeServiceJob(parts[1], r.partObjects(2, 0, nil))
			read = r.read().forDecision()
			if read.State != tc.want {
				t.Fatalf("after all parts completed: state %v (%s), want %v", read.State, read.Reason, tc.want)
			}
			for _, job := range append(plans, parts...) {
				r.requireWorkerWitness(job)
			}
			if tc.want == BuildFailed {
				if len(read.Failures.Jobs) != 1 || read.Failures.Jobs[0].Evidence.File == nil ||
					len(read.Failures.Jobs[0].Evidence.File.Targets) != 1 ||
					read.Failures.Jobs[0].Evidence.File.Targets[0].Label != "//a:a_test" {
					t.Fatalf("failed parts %+v, want the failed test //a:a_test", read.Failures.Jobs)
				}
			}
		})
	}
}

func TestMergeBotBuildServiceRun(t *testing.T) {
	t.Parallel()
	failedLabel := "//a:a_test"
	t.Run("passed", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		if read := r.partsRun(nil).forDecision(); read.State != BuildPassed {
			t.Fatalf("state %v (%s), want passed", read.State, read.Reason)
		}
		b, stagings := r.bot()
		r.stepBot(b)
		if !slices.Equal(stagings.ended, []StagingVerdict{StagingPassed}) {
			t.Fatalf("the staging ended %v, want passed so that the group lands", stagings.ended)
		}
		results, evidence := r.jr.kinds(BuildResult), r.jr.kinds(BuildEvidence)
		if len(results) != 1 || results[0].Result != "passed" || len(evidence) != 3 || evidence[1].Digest == "" || len(evidence[1].Objects) != 5 || evidence[1].GroupExit != "0 0" {
			t.Fatalf("results %+v, evidence %+v: want the pass and each Job's manifest recorded", results, evidence)
		}
		if len(r.publications) != 1 || results[0].TargetReportsDigest != r.publications[0].digest {
			t.Fatalf("result %+v, publications %+v; want one publication bound to the accepted result", results[0], r.publications)
		}
		reports := r.publications[0].batch.Reports
		if len(reports) != 2 || reports[0].Target != "//a:a_test" || reports[1].Target != "//b:b_test" {
			t.Fatalf("reports = %+v; want both planned tests", reports)
		}
		for _, report := range reports {
			if report.Result != "PASSED" || report.MissingOutput || len(report.Cases) != 1 ||
				report.Cases[0].Name != "fixture.WorkerTest.TestReportCase" || report.Cases[0].Status != "PASSED" {
				t.Fatalf("report = %+v; want the executed worker case to pass", report)
			}
		}
	})
	t.Run("failed_test_exit0", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		end := func() {
			read := r.partsRun(map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{failedLabel: "failed"})}})
			if read.State != BuildFailed || len(read.Failures.Jobs) != 1 {
				t.Fatalf("state %v (%s), %d failed parts; want a failure of one part", read.State, read.Reason, len(read.Failures.Jobs))
			}
		}
		end()
		b, stagings := r.bot()
		r.stepBot(b)
		r.finishSecondRun(b, stagings, end, failedLabel)
		if len(stagings.pushes) != 1 || len(stagings.cancels) != 0 || len(stagings.ended)+len(stagings.unknown) != 1 {
			t.Fatalf("pushes %v, cancels %v, ends %v %v: want R5's one verdict after the second run, no run again", stagings.pushes, stagings.cancels, stagings.ended, stagings.unknown)
		}
	})
	t.Run("failed_build_blocked_targets", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.targets = append(r.targets, buildTarget{Label: "//b:lib"}, buildTarget{Label: "//c:c_test", Test: true})
		parts := r.toParts(jobRun{})
		r.run(parts[0], jobRun{objects: r.partObjects(1, 1, map[string]string{"//b:lib": "build_failed", failedLabel: "aborted"})})
		r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
		read := r.read()
		if read.State != BuildFailed {
			t.Fatalf("state %v (%s), want a failure", read.State, read.Reason)
		}
		var labels []string
		for _, target := range read.Failures.Jobs[0].Evidence.File.Targets {
			labels = append(labels, target.Label)
		}
		if !slices.Contains(labels, failedLabel) || !slices.Contains(labels, "//b:lib") {
			t.Fatalf("failed targets %v; want the blocked test counted with the build failure", labels)
		}
		if read.TargetReports == nil {
			t.Fatal("accepted build failure has no target reports")
		}
		for _, report := range read.TargetReports.Reports {
			if report.Target == failedLabel {
				if report.Failure != "SKIPPED:" || report.Result != "" || report.MissingOutput || len(report.Cases) != 0 {
					t.Fatalf("blocked test report = %+v; want only the Bazel skip reason", report)
				}
				return
			}
		}
		t.Fatalf("no target report for blocked test %s", failedLabel)
	})
	t.Run("failed_build_blocked_targets_run_once_more", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.targets = append(r.targets, buildTarget{Label: "//b:lib"}, buildTarget{Label: "//c:c_test", Test: true})
		parts := r.toParts(jobRun{})
		r.run(parts[0], jobRun{objects: r.partObjects(1, 1, map[string]string{"//b:lib": "build_failed", failedLabel: "aborted"})})
		r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
		if read := r.read(); read.State != BuildFailed || len(read.Failures.Jobs) != 1 ||
			!slices.Equal(read.Failures.Jobs[0].Failed, []string{"//b:lib"}) || !slices.Equal(read.Failures.Jobs[0].Blocked, []string{failedLabel}) {
			t.Fatalf("read = %+v; want //b:lib failed and %s blocked in one part", read, failedLabel)
		}
		b, stagings := r.bot()
		r.stepBot(b)
		want := []string{failedLabel, "//b:lib"}
		if len(stagings.ended)+len(stagings.unknown) != 0 || len(stagings.pushes) != 1 || stagings.pushes[0].Reason != PushSecondRun ||
			!slices.Equal(stagings.pushes[0].Named, want) || stagings.pushes[0].NamedOf != r.push.N {
			t.Fatalf("ends %v %v, pushes %+v; want one second run of %v after push %d, without the passing //b:b_test and //c:c_test",
				stagings.ended, stagings.unknown, stagings.pushes, want, r.push.N)
		}
	})
	t.Run("failed_unknown", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.s.Members = r.s.Members[:1]
		end := func() {
			if read := r.partsRun(map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{failedLabel: "failed"})}}); read.State != BuildFailed {
				t.Fatalf("state %v (%s), want a failure", read.State, read.Reason)
			}
		}
		end()
		b, stagings := r.bot()
		r.stepBot(b)
		r.finishSecondRun(b, stagings, end, failedLabel)
		if len(stagings.unknown) != 1 || len(stagings.pushes) != 1 {
			t.Fatalf("unknown ends %v, pushes %v: want R5's unknown cause for a one-member unit after its second run", stagings.unknown, stagings.pushes)
		}
	})
	for _, tc := range []struct {
		name, want string
		read       func(r *buildRig) BuildRead
	}{
		{"launcher_failed_job", "ended Failed (PodFailurePolicy)", func(r *buildRig) BuildRead {
			read := r.lostRun(jobRun{end: "failed:PodFailurePolicy"})
			if len(r.bkt.reads) != 0 {
				t.Fatalf("read result objects from the failed Job: %v", r.bkt.reads)
			}
			return read
		}},
		{"evicted", "ended Failed (BackoffLimitExceeded)", func(r *buildRig) BuildRead {
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.admit(plan)
			r.read()
			r.run(plan, jobRun{end: "failed:BackoffLimitExceeded"})
			return r.read()
		}},
		{"deadline", "ended Failed (DeadlineExceeded)", func(r *buildRig) BuildRead {
			return r.lostRun(jobRun{end: "failed:DeadlineExceeded"})
		}},
		{"killed", "ended Failed (PodFailurePolicy)", func(r *buildRig) BuildRead {
			r.read()
			r.mgr.edit(r.jobName(r.jobsOf(BuildRolePlan)[0]), func(j *fakeBuildJob) {
				j.job.Failed, j.job.FailedReason = true, "PodFailurePolicy"
			})
			return r.read()
		}},
		{"refused", "refused the create", func(r *buildRig) BuildRead {
			r.mgr.refuse = true
			r.read()
			return r.read()
		}},
		{"job_gone", "no Job with its run token", func(r *buildRig) BuildRead {
			r.read()
			r.mgr.remove(r.jobName(r.jobsOf(BuildRolePlan)[0]))
			return r.read()
		}},
		{"job_marked_for_deletion", "marked for deletion", func(r *buildRig) BuildRead {
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.admit(plan)
			r.read()
			r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) { j.job.DeletionAt = r.now })
			return r.read()
		}},
		{"job_completed_after_its_deletion_mark", "marked for deletion", func(r *buildRig) BuildRead {
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.run(plan, jobRun{objects: r.planObjects()})
			r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) { j.job.DeletionAt = j.job.CompletedAt.Add(-time.Second) })
			return r.read()
		}},
		{"part_missing_no_result", "no Job with its run token", func(r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			r.completeServiceJob(parts[0], r.partObjects(1, 0, nil))
			r.mgr.remove(r.jobName(parts[1]))
			return r.read()
		}},
		{"evidence_off_plan", "share is not the plan's", func(r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			objects := r.partObjects(1, 0, nil)
			off := r.partObjects(2, 0, nil)
			objects[BuildPartObject] = mustJSON(func() buildPart {
				p := r.plan()
				return buildPart{Commit: r.s.SHA, Base: p.Base, BaseFiles: p.BaseFiles, TargetsSHA256: p.TargetsSHA256, Part: 1, Arch: "amd64", Share: p.Parts[1].Targets}
			}())
			r.run(parts[0], jobRun{objects: objects})
			r.run(parts[1], jobRun{objects: off})
			return r.read()
		}},
		{"log_says_passed", "ended Failed", func(r *buildRig) BuildRead {
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.bkt.write(r.tester.Settings.object(plan, "pod.log"), []byte("the test passed\nLEGION_REMOTE_TEST_EXIT=0\n"))
			r.run(plan, jobRun{objects: r.planObjects(), end: "failed:BackoffLimitExceeded"})
			return r.read()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			read := tc.read(r)
			wantNoResult(t, read, tc.want)
			b, stagings := r.bot()
			r.stepBot(b)
			if len(stagings.ended) != 0 || len(stagings.unknown) != 0 || len(stagings.left) != 0 {
				t.Fatalf("a run with no result ended the staging: %v %v", stagings.ended, stagings.unknown)
			}
			if len(stagings.pushes) != 1 || stagings.pushes[0].N != r.push.N+1 || stagings.cancels[BuildServiceWork] != 1 {
				t.Fatalf("pushes %v, cancels %v: want the next push of the same commit", stagings.pushes, stagings.cancels)
			}
		})
	}
	t.Run("job_marked_for_deletion_after_it_completed", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		markAfterCompletion := func(name string) {
			r.mgr.edit(r.jobName(name), func(j *fakeBuildJob) { j.job.DeletionAt = j.job.CompletedAt.Add(time.Second) })
		}
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.run(plan, jobRun{objects: r.planObjects()})
		markAfterCompletion(plan)
		if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) {
			t.Fatalf("a plan Job marked for deletion after it completed: state %v (%s), %d part Jobs; want its result taken and its parts started",
				read.State, read.Reason, len(r.jobsOf(BuildRolePart)))
		}
		parts := r.jobsOf(BuildRolePart)
		for i, part := range parts {
			r.run(part, jobRun{objects: r.partObjects(i+1, 0, nil)})
			markAfterCompletion(part)
		}
		if read := r.read(); read.State != BuildPassed {
			t.Fatalf("part Jobs marked for deletion after they completed: state %v (%s); want passed", read.State, read.Reason)
		}
	})
	t.Run("admitted_at_59", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		r.now = r.now.Add(59 * time.Minute)
		if read := r.read(); read.State != BuildPending {
			t.Fatalf("a Job not yet admitted at 59 minutes: state %v (%s), want the run to wait", read.State, read.Reason)
		}
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan)
		if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobAdmitted)) != 1 {
			t.Fatalf("the admission within the deadline was not recorded: %+v", read)
		}
		r.completeServiceJob(plan, r.planObjects())
		if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 2 {
			t.Fatalf("a Job admitted at 59 minutes: state %v (%s), %d parts", read.State, read.Reason, len(r.jobsOf(BuildRolePart)))
		}
	})
	t.Run("not_admitted_at_61", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.now = r.now.Add(61 * time.Minute)
		wantNoResult(t, r.read(), "not admitted within 1h0m0s")
		if _, found, _ := r.mgr.GetJob(context.Background(), r.jobName(plan)); found {
			t.Fatal("the bot gave up the Job and left it on the manager")
		}
	})
	t.Run("end_at_14_after_deadline", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan)
		r.read()
		r.now = r.now.Add(r.tester.Settings.Deadline + 14*time.Minute)
		if read := r.read(); read.State != BuildPending {
			t.Fatalf("14 minutes after the deadline: state %v (%s), want the run to wait", read.State, read.Reason)
		}
		r.completeServiceJob(plan, r.planObjects())
		if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 2 {
			t.Fatalf("completed 14 minutes after the deadline: state %v (%s), want the next two part Jobs", read.State, read.Reason)
		}
	})
	t.Run("no_end_at_16_after_deadline", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan)
		r.read()
		r.now = r.now.Add(r.tester.Settings.Deadline + 16*time.Minute)
		wantNoResult(t, r.read(), "no terminal condition")
	})
	t.Run("completed_before_read_after_deadline", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			afterDeadline time.Duration
			dropWorkload  bool
			noCompletion  bool
			wantLoss      string
		}{
			{name: "within_grace", afterDeadline: 14 * time.Minute},
			{name: "within_grace_without_workload", afterDeadline: 14 * time.Minute, dropWorkload: true},
			{name: "past_grace", afterDeadline: 16 * time.Minute, wantLoss: "the Job reached its terminal condition 16m0s after its deadline, past the limit of 15m0s"},
			{name: "past_grace_without_workload", afterDeadline: 16 * time.Minute, dropWorkload: true, wantLoss: "the Job reached its terminal condition 16m0s after its deadline, past the limit of 15m0s"},
			{name: "no_completion_time", afterDeadline: 16 * time.Minute, noCompletion: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := newBuildRig(t)
				r.read()
				plan := r.jobsOf(BuildRolePlan)[0]
				r.admit(plan)
				deadline := r.now.Add(r.tester.Settings.Deadline)
				r.read()
				r.now = deadline.Add(tc.afterDeadline)
				r.completeServiceJob(plan, r.planObjects())
				name, uid := r.jobName(plan), r.jobUID(plan)
				if tc.dropWorkload {
					r.mgr.edit(name, func(j *fakeBuildJob) { j.workload = BuildWorkload{} })
				}
				if tc.noCompletion {
					r.mgr.edit(name, func(j *fakeBuildJob) { j.job.CompletedAt = time.Time{} })
				}
				r.now = deadline.Add(17 * time.Minute)
				read := r.read()
				parts := r.jobsOf(BuildRolePart)
				if tc.wantLoss != "" {
					wantNoResult(t, read, tc.wantLoss)
					if len(parts) != 0 || len(r.bkt.reads) != 0 {
						t.Fatalf("the late plan started part Jobs %v or read objects %v", parts, r.bkt.reads)
					}
					if !slices.Equal(r.mgr.deletes, []string{name + "/" + uid}) {
						t.Fatalf("manager deletes = %v, want a single delete of %s with UID %s", r.mgr.deletes, name, uid)
					}
					return
				}
				if read.State != BuildPending || len(parts) != 2 {
					t.Fatalf("state %v (%s), parts %v; want two part Jobs", read.State, read.Reason, parts)
				}
				for i, part := range parts {
					r.completeServiceJob(part, r.partObjects(i+1, 0, nil))
				}
				if read := r.read(); read.State != BuildPassed {
					t.Fatalf("state %v (%s), want passed", read.State, read.Reason)
				}
			})
		}
	})
	t.Run("admitted_after_61", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		created := r.now
		r.now = r.now.Add(70 * time.Minute)
		r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) {
			j.workload = BuildWorkload{Admitted: true, AdmittedAt: created.Add(61 * time.Minute), Cluster: rigWorker}
		})
		wantNoResult(t, r.read(), "past the limit")
	})
	t.Run("first_seen_complete_past_admission_cutoff", func(t *testing.T) {
		t.Parallel()
		for _, evidence := range []string{"late", "missing"} {
			t.Run(evidence, func(t *testing.T) {
				r := newBuildRig(t)
				r.read()
				plan := r.jobsOf(BuildRolePlan)[0]
				r.now = r.now.Add(61 * time.Minute)
				r.completeServiceJob(plan, r.planObjects())
				reason := "not admitted within 1h0m0s"
				if evidence == "late" {
					r.admit(plan)
					reason = "past the limit"
				} else {
					r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) { j.workload = BuildWorkload{} })
				}
				wantNoResult(t, r.read(), reason)
				if len(r.bkt.reads) != 0 || len(r.jobsOf(BuildRolePart)) != 0 || len(r.jr.kinds(BuildJobAdmitted)) != 0 {
					t.Fatalf("late or missing admission gave bucket reads %v, part Jobs %v, admission events %v",
						r.bkt.reads, r.jobsOf(BuildRolePart), r.jr.kinds(BuildJobAdmitted))
				}
			})
		}
	})
	t.Run("first_seen_complete_with_timely_admission", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		admitted := r.now.Add(59 * time.Minute)
		r.now = admitted
		r.admit(plan)
		r.completeServiceJob(plan, r.planObjects())
		r.now = r.now.Add(2 * time.Minute)
		if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 2 {
			t.Fatalf("the first read of a timely completed plan gave state %v (%s), with parts %v", read.State, read.Reason, r.jobsOf(BuildRolePart))
		}
		if events := r.jr.kinds(BuildJobAdmitted); len(events) != 1 || events[0].Job != plan || !events[0].At.Equal(admitted) {
			t.Fatalf("admission events = %+v, want the plan admitted at %v", events, admitted)
		}
	})
	t.Run("admitted_without_timestamp", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) {
			j.workload = BuildWorkload{Admitted: true, Cluster: rigWorker}
		})
		wantNoResult(t, r.read(), "admitted without an admission timestamp")
	})
	t.Run("workload_disappears_after_admission", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan)
		r.read()
		r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) {
			j.workload = BuildWorkload{}
		})
		wantNoResult(t, r.read(), "manager Workload is gone after admission")
	})
	t.Run("published_results_without_manager_completion", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan)
		r.publish(plan, jobRun{objects: r.planObjects()})
		r.read()
		r.now = r.now.Add(r.tester.Settings.Deadline + 16*time.Minute)
		wantNoResult(t, r.read(), "no terminal condition")
		if len(r.bkt.reads) != 0 {
			t.Fatalf("read result objects before the Job completed: %v", r.bkt.reads)
		}
	})
	t.Run("result_replayed_after_restart", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		if read := r.partsRun(nil); read.State != BuildPassed {
			t.Fatalf("state %v (%s), want passed", read.State, read.Reason)
		}
		b, stagings := r.bot()
		stagings.failEnds = 1
		r.now = r.now.Add(time.Second)
		if _, err := r.tester.step(context.Background(), b, r.s, r.push, r.now, &causeCache{}); err == nil {
			t.Fatal("the cut-off end reported no error")
		}
		r.restart(func(tester *BuildTester) { tester.Manager = newFakeManager() })
		b.BuildTester = r.tester
		r.stepBot(b)
		if !slices.Equal(stagings.ended, []StagingVerdict{StagingPassed}) || len(stagings.pushes) != 0 {
			t.Fatalf("after the restart the staging ended %v with pushes %v, want the recorded pass", stagings.ended, stagings.pushes)
		}
		results := r.jr.kinds(BuildResult)
		if len(results) != 1 || len(r.publications) != 1 || results[0].TargetReportsDigest != r.publications[0].digest {
			t.Fatalf("restart left results %+v and publications %+v; want exactly the original accepted publication", results, r.publications)
		}
	})
	t.Run("old_result_replayed_without_reports", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		if err := r.jr.AppendBuildEvent(t.Context(), BuildEvent{Repo: r.s.Repo, Staging: r.s.ID, Push: r.push.N, Kind: BuildResult, Result: "passed"}); err != nil {
			t.Fatal(err)
		}
		b, stagings := r.bot()
		r.stepBot(b)
		if len(stagings.ended) != 0 || len(stagings.pushes) != 1 || len(r.jr.kinds(BuildResult)) != 1 ||
			len(r.publications) != 0 || len(r.mgr.creates) != 0 {
			t.Fatalf("old pass gave ends %v, pushes %v, publications %v, new Jobs %v; want a rerun request without using the incomplete pass",
				stagings.ended, stagings.pushes, r.publications, r.mgr.creates)
		}
	})
	t.Run("failed_readable_incomplete_alone", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.s.Members = r.s.Members[:1]
		end := func() {
			objects := r.partObjects(1, 3, map[string]string{failedLabel: "failed"})
			objects[BuildFailedObject] = []byte(`{"version":2,"complete":false,"targets_only":true,"oom_kills":{"machine":0,"cgroup":0},` +
				`"global_names":[],"global_suffixes":[],"global_dirs":[],"packages":[],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":[]}]}`)
			if read := r.partsRun(map[int]jobRun{1: {objects: objects}}); read.State != BuildFailed {
				t.Fatalf("state %v (%s), want a failure", read.State, read.Reason)
			}
		}
		end()
		b, stagings := r.bot()
		r.stepBot(b)
		r.finishSecondRun(b, stagings, end, failedLabel)
		if len(stagings.ended) != 0 || !slices.Equal(stagings.unknown, []string{"the failed targets do not identify a unique responsible member of this unit"}) {
			t.Fatalf("ends %v, left %+v, unknown %v: want the member to run once more alone on main", stagings.ended, stagings.left, stagings.unknown)
		}
	})
	t.Run("bep_failed_configuration_then_passed_exit3", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		objects := r.partObjects(1, 3, nil)
		const output = "testlogs/a/a_test/test.xml"
		objects[BuildBEPObject] = []byte(bepIdentity(r.s.SHA, r.s.BaseSHA) + bepTwoConfigurations(failedLabel, output) + bepEnd(3))
		objects[output] = []byte(twoConfigurationXML)
		if read := r.partsRun(map[int]jobRun{1: {objects: objects}}).forDecision(); read.State != BuildFailed || read.MissingTestOutput != "" {
			t.Fatalf("state %v (%s), missing test output %q; want the failure with both configurations' reports", read.State, read.Reason, read.MissingTestOutput)
		}
	})
	t.Run("complete_between_reads", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan)
		r.publish(plan, jobRun{objects: r.planObjects()})
		r.mgr.beforeWorkload = func() {
			r.finishJob(plan, jobRun{})
			r.mgr.beforeWorkload = nil
		}
		if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 0 || len(r.bkt.reads) != 0 {
			t.Fatalf("the pass that saw the Job running: state %v (%s), want it to wait", read.State, read.Reason)
		}
		if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 2 {
			t.Fatalf("the next pass: state %v (%s), %d part Jobs; want the plan taken", read.State, read.Reason, len(r.jobsOf(BuildRolePart)))
		}
	})
	t.Run("durable_loss_with_cleanup_unavailable", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		parts := r.toParts(jobRun{})
		if err := r.tester.append(t.Context(), r.s, r.push.N, BuildEvent{Kind: BuildJobLost, Job: parts[0], Reason: "failed job", At: r.now}); err != nil {
			t.Fatal(err)
		}
		r.mgr.getError = errors.New("manager unavailable")
		if _, err := r.tester.Read(t.Context(), r.s, r.push, r.now); !errors.Is(err, r.mgr.getError) {
			t.Fatalf("cleanup error before grace = %v, want the manager error", err)
		}
		r.now = r.now.Add(r.tester.Settings.EndGrace + time.Second)
		wantNoResult(t, r.read(), "failed job")
		if len(r.mgr.deletes) != 0 {
			t.Fatalf("cleanup attempted to delete unchecked Jobs: %v", r.mgr.deletes)
		}
	})
	t.Run("third_no_result_discards_followers", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		b, stagings := r.bot()
		stagings.followers = []string{"the staging chained behind"}
		for n := 1; n <= 3; n++ {
			r.push = StagingPush{N: n}
			r.read()
			r.run(r.jobsOf(BuildRolePlan)[0], jobRun{objects: r.planObjects(), end: "failed:PodFailurePolicy"})
			r.stepBot(b)
		}
		if len(stagings.pushes) != 2 {
			t.Fatalf("pushes %v: want two runs again and no fourth run", stagings.pushes)
		}
		if !slices.Equal(stagings.ended, []StagingVerdict{StagingCancelledThrice}) || len(stagings.followers) != 0 || len(stagings.discarded) != 1 {
			t.Fatalf("the staging ended %v, followers %v: want the third end with no result to end it and discard its follower", stagings.ended, stagings.followers)
		}
	})
	t.Run("coverage_requires_reconciled_plan", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			edit func(*buildPlan, *[]buildTarget)
			want string
		}{
			{
				name: "all_unserved_tests",
				want: "test //i:first_test has no compatible runner; test //i:second_test has no compatible runner; test //m:standalone_test is tagged manual; the full run would omit it",
			},
			{
				name: "duplicate_drop",
				edit: func(p *buildPlan, _ *[]buildTarget) { p.Dropped = append(p.Dropped, p.Dropped[1]) },
				want: "the plan drops target //i:first_test twice",
			},
			{
				name: "omitted_inventory_label",
				edit: func(_ *buildPlan, inventory *[]buildTarget) {
					*inventory = append(*inventory, buildTarget{Label: "//z:missing_test", Test: true})
				},
				want: `the plan omits targets in the inventory: ["//z:missing_test"]`,
			},
			{
				name: "invented_partition_label",
				edit: func(p *buildPlan, _ *[]buildTarget) {
					p.Parts[1].Targets = append(p.Parts[1].Targets, "//z:invented_test")
				},
				want: "the plan's parts hold target //z:invented_test, which its list does not",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newBuildRig(t)
				p := r.plan()
				p.Dropped = append(p.Dropped,
					buildDropped{Label: "//i:first_test", Reason: droppedIncompatible},
					buildDropped{Label: "//i:second_test", Reason: droppedIncompatible},
					buildDropped{Label: "//m:standalone_test", Reason: droppedManual},
					buildDropped{Label: "//m:wrapped_test", Reason: droppedManual},
				)
				inventory := append(slices.Clone(p.Targets),
					buildTarget{Label: "//m:manual_library"},
					buildTarget{Label: "//i:first_test", Test: true},
					buildTarget{Label: "//i:second_test", Test: true},
					buildTarget{Label: "//m:standalone_test", Test: true},
					buildTarget{Label: "//m:wrapped_test", Test: true, Owners: []string{"//a:a_test"}},
				)
				if tc.edit != nil {
					tc.edit(&p, &inventory)
				}
				data := map[string][]byte{BuildPlanObject: mustJSON(p), BuildInventoryObject: mustJSON(inventory)}
				r.lostRun(jobRun{objects: data})
				b, stagings := r.bot()
				r.stepBot(b)
				results := r.jr.kinds(BuildResult)
				if len(results) != 1 || results[0].Result != "none" || results[0].Reason != "the plan is inconsistent: "+tc.want {
					t.Fatalf("results %+v; want only the plan diagnosis %q", results, tc.want)
				}
				evidence := r.jr.kinds(BuildEvidence)
				if len(evidence) != 1 || evidence[0].Digest == "" || len(evidence[0].Objects) != len(data) {
					t.Fatalf("evidence %+v; want the bound plan and inventory", evidence)
				}
				for _, obj := range evidence[0].Objects {
					if body, ok := data[obj.Name]; !ok || obj.Generation <= 0 || obj.SHA256 != sha256Hex(body) {
						t.Fatalf("object %+v does not identify the authenticated bytes", obj)
					}
				}
				if len(r.jobsOf(BuildRolePart)) != 0 || len(r.jr.kinds(BuildJobIntent)) != 1 || len(r.mgr.creates) != 1 ||
					len(stagings.ended) != 0 || len(stagings.pushes) != 1 || len(r.publications) != 0 {
					t.Fatalf("intents %+v, creates %v, ends %v, pushes %v, publications %v; want a retry without part Jobs or attribution",
						r.jr.kinds(BuildJobIntent), r.mgr.creates, stagings.ended, stagings.pushes, r.publications)
				}
			})
		}
	})
}

const (
	rigEvictionClass  = "spawn.REMOTE_CACHE_EVICTED"
	rigEvictionDetail = `{"message":"remote cache lost the action output","spawn":{"code":"REMOTE_CACHE_EVICTED"}}`
	rigWorkerClass    = "worker.NO_RESPONSE"
	rigWorkerDetail   = `{"message":"worker stopped responding","worker":{"code":"NO_RESPONSE"}}`
	rigPrepareClass   = "worker.PREPARE_FAILURE"
	rigPrepareDetail  = `{"message":"could not prepare the worker","worker":{"code":"PREPARE_FAILURE"}}`
	rigCompileLog     = "a/a.go:1: undefined: widget"
	rigCompileDetail  = `{"message":"compile failed","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":1}}`
)

func rigFailedTargetFile(label, status, class, log string, infrastructure bool) []byte {
	pkg, _, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	var exit int32
	if class == ownBuildFailureClass {
		exit = 1
	}
	return mustJSON(FailedTargetsFile{
		Version: FailedTargetsVersion, Complete: true, Packages: []string{"", pkg},
		GlobalNames: []string{"go.mod"}, GlobalSuffixes: []string{}, GlobalDirs: []string{},
		Targets: []FailedTarget{{Label: label, Status: status, Inputs: []string{pkg + "/BUILD.bazel", pkg + "/" + pkg + ".go"},
			Class: class, Exit: exit, Log: log, Infrastructure: infrastructure}},
	})
}

func TestBuildServiceRetriesAuthenticatedPretestTransportFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, class, detail string
		actionExit          int
	}{
		{name: "remote_cache_eviction", class: rigEvictionClass, detail: rigEvictionDetail, actionExit: 39},
		{name: "worker_no_response", class: rigWorkerClass, detail: rigWorkerDetail, actionExit: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkBuildServiceTransportRetry(t, tc.class, tc.detail, tc.actionExit)
		})
	}
}

func checkBuildServiceTransportRetry(t *testing.T, class, detail string, actionExit int) {
	t.Helper()
	r := newBuildRig(t)
	b, stagings := r.bot()
	b.Modes[r.s.Repo] = ModeLand
	stagings.followers = []string{"next staging"}
	const label = "//a:a_test"
	const blocked = "//c:c_test"
	r.targets = append(r.targets, buildTarget{Label: blocked, Test: true})
	const prefix = "automation/merge-bot-build/01940000-0000-7000-8000-000000000001/"
	r.push = StagingPush{N: 1, Run: 750, Ref: prefix + "1"}
	members := slices.Clone(r.s.Members)
	for _, nextRef := range []string{prefix + "2", prefix + "3", ""} {
		parts := r.toParts(jobRun{})
		objects := r.partObjects(1, 1, map[string]string{label: "missing", blocked: "aborted"})
		bep := strings.TrimSuffix(string(objects[BuildBEPObject]), bepEnd(1))
		objects[BuildBEPObject] = []byte(bep + bepFailedAction(label, "k8", actionExit, detail) +
			bepBuildFailure(label, "k8", detail) + bepHaltedTest(blocked, "k8") + bepEnd(1))
		objects[BuildFailedObject] = rigFailedTargetFile(label, "FAILED_TO_BUILD", class, "transport unavailable", true)
		r.run(parts[0], jobRun{objects: objects})
		r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
		r.stepBot(b)

		n := r.push.N
		if nextRef != "" {
			if len(stagings.pushes) != n || len(stagings.ended) != 0 || len(stagings.unknown) != 0 || len(stagings.left) != 0 ||
				!slices.Equal(stagings.followers, []string{"next staging"}) {
				t.Fatalf("attempt %d: pushes %+v, ends %v %v, departures %+v, followers %v; want only a retry of the whole staging",
					n, stagings.pushes, stagings.ended, stagings.unknown, stagings.left, stagings.followers)
			}
			next, parent := stagings.pushes[n-1], stagings.pushParents[n-1]
			if next.N != n+1 || next.Ref != nextRef || next.Reason != PushRunsAgain ||
				parent != (buildPushParent{r.s.Repo, r.s.ID, n, r.push.Run}) {
				t.Fatalf("retry %+v of %+v; want next push of %s/%s/%d with ref %s", next, parent, r.s.Repo, r.s.ID, n, nextRef)
			}
			r.push = next
		} else if len(stagings.pushes) != 2 || !slices.Equal(stagings.ended, []StagingVerdict{StagingCancelledThrice}) ||
			!slices.Equal(stagings.discarded, []string{"next staging"}) {
			t.Fatalf("attempt %d: pushes %+v, ends %v, discarded %v; want the third no-result to end the staging",
				n, stagings.pushes, stagings.ended, stagings.discarded)
		}
		if !slices.EqualFunc(r.s.Members, members, func(a, b Member) bool { return a.Number == b.Number && a.Head == b.Head }) ||
			len(r.publications) != 0 || stagings.cancels[BuildServiceWork] != n {
			t.Fatalf("attempt %d: members %+v, publications %d, cancels %v; want unchanged members and no check result", n, r.s.Members, len(r.publications), stagings.cancels)
		}
		results := r.jr.kinds(BuildResult)
		if len(results) != n || results[n-1].Result != "none" ||
			results[n-1].Reason != "part 1 failed before any test attempt ("+class+"): action result lost" ||
			len(results[n-1].FailedParts) != 1 || results[n-1].FailedParts[0].Job != parts[0] ||
			results[n-1].TargetReportsDigest != "" {
			t.Fatalf("attempt %d: results %+v; want %s and its failed part recorded without an accepted test result", n, results, class)
		}
		file := results[n-1].FailedParts[0].File
		if file == nil || !slices.ContainsFunc(file.Targets, func(target FailedTarget) bool {
			return target.Label == label && target.Status == "FAILED_TO_BUILD" && target.Class == class
		}) {
			t.Fatalf("attempt %d: failed-target evidence %+v; want %s for %s", n, file, class, label)
		}
		evidence := r.jr.kinds(BuildEvidence)
		if len(evidence) != n*3 || !slices.ContainsFunc(evidence, func(e BuildEvent) bool {
			return e.Push == n && e.Job == parts[0] && e.Digest != "" && e.GroupExit == "1 0" &&
				slices.ContainsFunc(e.Objects, func(o BuildObjectRef) bool { return o.Name == BuildBEPObject && o.Generation > 0 && o.SHA256 != "" })
		}) {
			t.Fatalf("attempt %d: evidence %+v; want the plan and both parts, including the bound build event stream", n, evidence)
		}
	}
}

func TestBuildServiceDoesNotRetryNonSetupFailures(t *testing.T) {
	t.Parallel()
	const target = "//a:a_test"
	const later = "//b:b_test"
	compile := bepBuildFailure(target, "compile", rigCompileDetail)
	eviction := bepBuildFailure(target, "cache", rigEvictionDetail)
	prepare := bepBuildFailure(target, "worker", rigPrepareDetail)
	for _, tc := range []struct {
		name, events, finish, writerClass string
		otherPartFails, attempt           bool
		secondRunsAgain                   bool
		verdict                           StagingVerdict
		leftTest, leftLog                 string
	}{
		{name: "compile", events: compile, writerClass: ownBuildFailureClass, verdict: StagingLeaves, leftTest: target, leftLog: rigCompileLog},
		{name: "compile_before_eviction", events: compile + eviction, verdict: StagingSplits},
		{name: "compile_after_eviction", events: eviction + compile, verdict: StagingSplits},
		{name: "compile_action", events: bepFailedAction(target, "compile", 1, rigCompileDetail) + eviction,
			writerClass: rigEvictionClass, verdict: StagingSplits},
		{name: "later_test_failure", events: eviction, writerClass: rigEvictionClass, otherPartFails: true, secondRunsAgain: true},
		{name: "after_test_progress", events: prepare + `{"id":{"testProgress":{"label":"//a:a_test"}},"testProgress":{}}` + "\n",
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "after_cached_result", events: prepare + `{"id":{"testResult":{"label":"//a:a_test"}},"testResult":{"cachedLocally":true}}` + "\n",
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "after_executed_summary", events: prepare + bepSummary(target, "worker", "FAILED_TO_BUILD"),
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "after_cached_summary", events: prepare + `{"id":{"testSummary":{"label":"//a:a_test"}},"testSummary":{"overallStatus":"TOOL_HALTED_BEFORE_TESTING","totalNumCached":1}}` + "\n",
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "after_summary_attempt_count", events: prepare + `{"id":{"testSummary":{"label":"//a:a_test"}},"testSummary":{"overallStatus":"TOOL_HALTED_BEFORE_TESTING","attemptCount":1}}` + "\n",
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "halted_summary_with_unbound_completion", events: eviction + `{"id":{"testSummary":{"label":"//a:a_test"}},"testSummary":{"overallStatus":"TOOL_HALTED_BEFORE_TESTING"},"completed":{"success":true}}` + "\n",
			writerClass: rigEvictionClass, verdict: StagingSplits},
		{name: "successful_completion_before_prepare", events: bepCompletion(target, "other", true) + prepare,
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "successful_completion_after_prepare", events: prepare + bepCompletion(target, "other", true),
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "conflicting_action", events: bepFailedAction(target, "worker", 1, rigWorkerDetail) + prepare,
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "conflicting_finish", events: prepare, finish: `{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":1},"failureDetail":` + rigWorkerDetail + `},"lastMessage":true}` + "\n",
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "unknown_worker", events: bepBuildFailure(target, "worker", `{"worker":{"code":"FUTURE_FAILURE"}}`),
			writerClass: "worker.FUTURE_FAILURE", verdict: StagingSplits},
		{name: "worker_request", events: bepBuildFailure(target, "worker", `{"worker":{"code":"REQUEST_FAILURE"}}`),
			writerClass: "worker.REQUEST_FAILURE", verdict: StagingSplits},
		{name: "worker_finish", events: bepBuildFailure(target, "worker", `{"worker":{"code":"FINISH_FAILURE"}}`),
			writerClass: "worker.FINISH_FAILURE", verdict: StagingSplits},
		{name: "worker_parse", events: bepBuildFailure(target, "worker", `{"worker":{"code":"PARSE_RESPONSE_FAILURE"}}`),
			writerClass: "worker.PARSE_RESPONSE_FAILURE", verdict: StagingSplits},
		{name: "worker_borrow", events: bepBuildFailure(target, "worker", `{"worker":{"code":"BORROW_FAILURE"}}`),
			writerClass: "worker.BORROW_FAILURE", verdict: StagingSplits},
		{name: "conflicting_categories", events: bepBuildFailure(target, "worker", `{"worker":{"code":"PREPARE_FAILURE"},"spawn":{"code":"REMOTE_CACHE_EVICTED"}}`),
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "duplicate_worker_code", events: bepBuildFailure(target, "worker", `{"worker":{"code":"BORROW_FAILURE","code":"PREPARE_FAILURE"}}`),
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "malformed_worker_detail", events: bepBuildFailure(target, "worker", `{"worker":{"code":"PREPARE_FAILURE","spawnExitCode":null}}`),
			writerClass: rigPrepareClass, verdict: StagingSplits},
		{name: "writer_with_no_class", events: prepare, verdict: StagingSplits},
		{name: "after_test_attempt", events: eviction, writerClass: rigEvictionClass, attempt: true, secondRunsAgain: true},
		{name: "writer_hint_only", events: bepBuildFailure(target, "cache", `{"message":"spawn.REMOTE_CACHE_EVICTED"}`),
			writerClass: rigEvictionClass, verdict: StagingSplits},
		{name: "wrong_detail_category", events: bepBuildFailure(target, "cache", `{"spawn.REMOTE_CACHE_EVICTED":{}}`),
			writerClass: rigEvictionClass, verdict: StagingSplits},
		{name: "unclassified", events: bepBuildFailure(target, "cache", `{"spawn":{"code":"TIMEOUT"}}`),
			writerClass: "spawn.TIMEOUT", verdict: StagingSplits},
		{name: "conflicting_writer", events: eviction, writerClass: "spawn.TIMEOUT", verdict: StagingSplits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			if tc.attempt {
				r.targets = append(r.targets, buildTarget{Label: "//c:c_test", Test: true})
			}
			log := "cache miss"
			if tc.writerClass == ownBuildFailureClass {
				log = rigCompileLog
			}
			fail := func() []string {
				parts := r.toParts(jobRun{})
				objects := r.partObjects(1, 1, map[string]string{target: "missing"})
				bep := strings.TrimSuffix(string(objects[BuildBEPObject]), bepEnd(1))
				finish := tc.finish
				if finish == "" {
					finish = bepEnd(1)
				}
				objects[BuildBEPObject] = []byte(bep + tc.events + finish)
				objects[BuildFailedObject] = rigFailedTargetFile(target, "FAILED_TO_BUILD", tc.writerClass, log,
					tc.writerClass != "" && tc.writerClass != ownBuildFailureClass)
				r.run(parts[0], jobRun{objects: objects})
				other := r.partObjects(2, 0, nil)
				if tc.otherPartFails {
					other = r.partObjects(2, 3, map[string]string{later: "failed"})
					other[BuildFailedObject] = rigFailedTargetFile(later, "FAILED", "", "", false)
				}
				r.run(parts[1], jobRun{objects: other})
				return parts
			}
			named := []string{target}
			if tc.otherPartFails {
				named = append(named, later)
			}
			runs := [][]string{fail()}
			b, stagings := r.bot()
			b.StagingGitHub = memberChanges{changes: map[int]MemberChange{
				1: {Number: 1, Files: []string{"a/a.go", "b/b.go"}},
				2: {Number: 2, Files: []string{"other.txt"}},
			}}
			r.stepBot(b)
			if len(stagings.cancels) != 0 {
				t.Fatalf("cancels %v after the first run; want no retry", stagings.cancels)
			}
			r.finishSecondRun(b, stagings, func() { runs = append(runs, fail()) }, named...)
			results := r.jr.kinds(BuildResult)
			if len(results) != len(runs) {
				t.Fatalf("results %+v; want one for each of the %d runs", results, len(runs))
			}
			judged := len(runs)
			if tc.secondRunsAgain {
				if len(stagings.ended) != 0 || len(stagings.pushes) != 2 || stagings.pushes[1].Reason != PushRunsAgain ||
					!slices.Equal(stagings.pushes[1].Named, named) || stagings.pushes[1].NamedOf != 1 || results[1].Result != "none" {
					t.Fatalf("ends %v, pushes %v, results %+v; want the second run, with no test attempt beside the eviction, to run again with the same named tests",
						stagings.ended, stagings.pushes, results)
				}
				judged = 1
			} else if !slices.Equal(stagings.ended, []StagingVerdict{tc.verdict}) || len(stagings.pushes) != 1 || len(stagings.cancels) != 0 {
				t.Fatalf("ends %v, pushes %v, cancels %v; want %s after the second run, without retry", stagings.ended, stagings.pushes, stagings.cancels, tc.verdict)
			}
			for i, parts := range runs[:judged] {
				if results[i].Result != "failed" ||
					!slices.ContainsFunc(results[i].FailedParts, func(part BuildFailedPart) bool {
						return part.Job == parts[0] && part.File != nil && slices.ContainsFunc(part.File.Targets, func(f FailedTarget) bool {
							return f.Label == target && f.Status == "FAILED_TO_BUILD" && f.Class == tc.writerClass && f.Log == log
						})
					}) {
					t.Fatalf("results %+v; want the original red record for %s", results, target)
				}
			}
			if tc.verdict == StagingLeaves {
				left := stagings.left[0]
				if len(left) != 1 || left[0].Number != 1 || left[0].Head != r.s.Members[0].Head ||
					left[0].Reason != LeftOwnFailure || left[0].Test != tc.leftTest || left[0].Log != tc.leftLog {
					t.Fatalf("departures %+v; want #1 at the tested head leaving for %s with log %q", left, tc.leftTest, tc.leftLog)
				}
			}
			if tc.otherPartFails {
				first := results[0]
				if len(first.FailedParts) != 2 ||
					!slices.ContainsFunc(first.FailedParts, func(part BuildFailedPart) bool {
						return part.Job == runs[0][1] && part.File != nil && slices.ContainsFunc(part.File.Targets, func(f FailedTarget) bool {
							return f.Label == later && f.Status == "FAILED"
						})
					}) {
					t.Fatalf("results %+v; want the later part's test failure alongside the eviction", first)
				}
			}
		})
	}
}

func TestBuildServiceDoesNotUseAnUnboundTransportFailure(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	parts := r.toParts(jobRun{})
	const label = "//a:a_test"
	objects := r.partObjects(1, 1, map[string]string{label: "missing"})
	objects[BuildBEPObject] = []byte(bepIdentity(r.s.SHA, r.s.BaseSHA) + bepBuildFailure(label, "k8", rigEvictionDetail) + bepEnd(1))
	objects[BuildFailedObject] = rigFailedTargetFile(label, "FAILED_TO_BUILD", rigEvictionClass, "cache miss", true)
	r.run(parts[0], jobRun{objects: objects, afterPublish: func(r *buildRig, job string, _ buildManifest) {
		r.bkt.mu.Lock()
		delete(r.bkt.objects, r.tester.Settings.object(job, BuildManifestObject))
		r.bkt.mu.Unlock()
	}})
	r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
	b, stagings := r.bot()
	r.stepBot(b)
	results := r.jr.kinds(BuildResult)
	if len(results) != 1 || results[0].Result != "none" || !strings.Contains(results[0].Reason, "stored no manifest") ||
		strings.Contains(results[0].Reason, rigEvictionClass) || len(results[0].FailedParts) != 0 ||
		len(r.jr.kinds(BuildEvidence)) != 0 || len(r.publications) != 0 || len(stagings.pushes) != 1 || len(stagings.ended) != 0 {
		t.Fatalf("results %+v, evidence %+v, pushes %v, ends %v; want the lost-run retry without taking unbound evidence",
			results, r.jr.kinds(BuildEvidence), stagings.pushes, stagings.ended)
	}
	t.Run("incomplete_bep", func(t *testing.T) {
		r := newBuildRig(t)
		parts := r.toParts(jobRun{})
		objects := r.partObjects(1, 1, map[string]string{label: "missing"})
		objects[BuildBEPObject] = []byte(bepIdentity(r.s.SHA, r.s.BaseSHA) + bepBuildFailure(label, "k8", rigPrepareDetail) +
			`{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":1}}}` + "\n")
		objects[BuildFailedObject] = rigFailedTargetFile(label, "FAILED_TO_BUILD", rigPrepareClass, "worker prepare failed", true)
		r.run(parts[0], jobRun{objects: objects})
		r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
		b, stagings := r.bot()
		r.stepBot(b)
		results := r.jr.kinds(BuildResult)
		if len(results) != 1 || results[0].Result != "none" || !strings.Contains(results[0].Reason, "BEP never reached its last message") ||
			strings.Contains(results[0].Reason, rigPrepareClass) || len(results[0].FailedParts) != 0 ||
			len(r.publications) != 0 || len(stagings.pushes) != 1 || len(stagings.ended) != 0 {
			t.Fatalf("results %+v, pushes %v, ends %v; want a retry without a diagnosis from the incomplete stream", results, stagings.pushes, stagings.ended)
		}
	})
	for _, tc := range []struct {
		name, event string
	}{
		{name: "duplicate_build_finished", event: `{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":1}}}`},
		{name: "aborted_build_finished", event: `{"id":{"buildFinished":{}},"aborted":{"reason":"INCOMPLETE"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBuildRig(t)
			parts := r.toParts(jobRun{})
			objects := r.partObjects(1, 1, map[string]string{label: "missing"})
			finish, metrics, _ := strings.Cut(bepEnd(1), "\n")
			objects[BuildBEPObject] = []byte(bepIdentity(r.s.SHA, r.s.BaseSHA) + bepBuildFailure(label, "k8", rigCompileDetail) +
				finish + "\n" + tc.event + "\n" + metrics)
			objects[BuildFailedObject] = rigFailedTargetFile(label, "FAILED_TO_BUILD", ownBuildFailureClass, rigCompileLog, false)
			r.run(parts[0], jobRun{objects: objects})
			r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
			b, stagings := r.bot()
			b.StagingGitHub = memberChanges{changes: map[int]MemberChange{
				1: {Number: 1, Files: []string{"a/a.go"}},
				2: {Number: 2, Files: []string{"b/b.go"}},
			}}
			r.stepBot(b)
			results := r.jr.kinds(BuildResult)
			if len(results) != 1 || results[0].Result != "none" || !strings.Contains(results[0].Reason, "duplicate or malformed buildFinished") ||
				len(results[0].FailedParts) != 0 || len(r.publications) != 0 || len(stagings.pushes) != 1 ||
				len(stagings.ended) != 0 || len(stagings.left) != 0 {
				t.Fatalf("results %+v, pushes %v, ends %v, departures %v; want a retry without blame from unusable finish events",
					results, stagings.pushes, stagings.ended, stagings.left)
			}
		})
	}
	const attempt = `{"testResult":{"label":"//a:a_test","configuration":{"id":"k8"},"run":1,"shard":1,"attempt":1}}`
	for _, tc := range []struct {
		name, event, reason string
		typed               bool
	}{
		{name: "announced_attempt_aborted", event: `{"id":` + attempt + `,"aborted":{"reason":"INCOMPLETE"}}` + "\n",
			reason: "part 1 failed before any test attempt (worker.NO_RESPONSE): action result lost", typed: true},
		{name: "missing_announced_attempt", reason: "the BEP is missing an announced action, target or test event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBuildRig(t)
			parts := r.toParts(jobRun{})
			objects := r.partObjects(1, 1, map[string]string{label: "missing"})
			completion := strings.Replace(bepBuildFailure(label, "k8", rigWorkerDetail), `"completed":`, `"children":[`+attempt+`],"completed":`, 1)
			objects[BuildBEPObject] = []byte(bepIdentity(r.s.SHA, r.s.BaseSHA) + completion + tc.event + bepEnd(1))
			objects[BuildFailedObject] = rigFailedTargetFile(label, "FAILED_TO_BUILD", rigWorkerClass, "response lost", true)
			r.run(parts[0], jobRun{objects: objects})
			r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
			b, stagings := r.bot()
			r.stepBot(b)
			results := r.jr.kinds(BuildResult)
			if len(results) != 1 || results[0].Result != "none" || !strings.Contains(results[0].Reason, tc.reason) ||
				(strings.Contains(results[0].Reason, rigWorkerClass) != tc.typed) || (len(results[0].FailedParts) > 0) != tc.typed ||
				len(r.publications) != 0 || len(stagings.pushes) != 1 || len(stagings.ended) != 0 {
				t.Fatalf("results %+v, pushes %v, ends %v; want no result for %q", results, stagings.pushes, stagings.ended, tc.reason)
			}
		})
	}
}

func TestMergeBotBuildServiceCreate(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.mgr.noAnswer = true
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.mgr.put(BuildJob{Name: plan + "-other", UID: "uid-other-sender", Labels: map[string]string{rigLabel: r.token(plan)}})
	wantNoResult(t, r.read(), "outcome is unknown")
	b, stagings := r.bot()
	r.stepBot(b)
	if len(r.mgr.deletes) != 0 {
		t.Fatalf("deletes reached the manager: %v", r.mgr.deletes)
	}
	if len(stagings.pushes) != 1 {
		t.Fatalf("pushes %v, want the staging run again", stagings.pushes)
	}
	r.mgr.noAnswer = false
	r.push = stagings.pushes[0]
	r.read()
	again := r.jobsOf(BuildRolePlan)
	if len(again) != 1 || again[0] == plan {
		t.Fatalf("the run again made plan Jobs %v, want one under a new name", again)
	}
	if r.token(again[0]) == r.token(plan) {
		t.Fatal("the run again reused the run token")
	}
}

func TestMergeBotBuildServiceLostCreateRejectsTheSameGeneratedJob(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.mgr.noAnswer = true
	r.read()
	plans := r.jobsOf(BuildRolePlan)
	if len(plans) != 1 || len(r.mgr.creates) != 1 {
		t.Fatalf("lost create did not leave exactly one plan: intents=%v manager=%v", plans, r.mgr.creates)
	}
	plan, name := plans[0], r.mgr.creates[0]
	job, exists, err := r.mgr.GetJob(t.Context(), name)
	if err != nil || !exists || !strings.HasPrefix(name, plan+"-") || job.UID == "" || job.Labels[rigLabel] != r.token(plan) {
		t.Fatalf("the generated Job does not match the intent's name and token: %+v, %t, %v", job, exists, err)
	}
	r.publishForJob(plan, name, jobRun{objects: r.planObjects()})
	r.mgr.edit(name, func(j *fakeBuildJob) {
		j.workload = BuildWorkload{Admitted: true, AdmittedAt: r.now, Cluster: rigWorker}
		j.job.Complete, j.job.CompletedAt = true, r.now
	})

	wantNoResult(t, r.read(), "outcome is unknown")
	if len(r.jr.kinds(BuildJobCreated)) != 0 || len(r.bkt.reads) != 0 || len(r.mgr.deletes) != 0 {
		t.Fatalf("without a create receipt the bot claimed the Job: receipts=%v reads=%v deletes=%v",
			r.jr.kinds(BuildJobCreated), r.bkt.reads, r.mgr.deletes)
	}
}

func TestMergeBotBuildServiceLostCreateWithForeignJobAtExactGeneratedName(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.mgr.noAnswer = true
	r.read()
	plans := r.jobsOf(BuildRolePlan)
	if len(plans) != 1 || len(r.mgr.creates) != 1 {
		t.Fatalf("lost create left %v plan intents and %v Job names, want one of each", plans, r.mgr.creates)
	}
	plan, name := plans[0], r.mgr.creates[0]
	sent, exists, err := r.mgr.GetJob(t.Context(), name)
	if err != nil || !exists || sent.UID == "" || sent.Labels[rigLabel] != r.token(plan) {
		t.Fatalf("could not identify the Job whose create reply was lost: %+v exists=%t err=%v", sent, exists, err)
	}
	foreign := sent
	foreign.UID = "uid-other-sender"
	r.mgr.put(foreign)
	wantNoResult(t, r.read(), "outcome is unknown")
	b, stagings := r.bot()
	r.stepBot(b)
	if len(r.mgr.deletes) != 0 || len(r.jr.kinds(BuildJobCreated)) != 0 || len(stagings.pushes) != 1 {
		t.Fatalf("foreign Job at the generated name: deletes=%v receipts=%v retries=%v", r.mgr.deletes, r.jr.kinds(BuildJobCreated), stagings.pushes)
	}
	r.mgr.noAnswer = false
	r.push = stagings.pushes[0]
	r.read()
	again := r.jobsOf(BuildRolePlan)
	if len(again) != 1 || len(r.mgr.creates) != 2 || r.mgr.creates[1] == name || r.token(again[0]) == r.token(plan) || len(r.mgr.deletes) != 0 {
		t.Fatalf("retry plans=%v created=%v deleted=%v; want a new Job name and token without deleting the foreign Job", again, r.mgr.creates, r.mgr.deletes)
	}
}

func TestMergeBotBuildServiceTester(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	b, _ := r.bot()
	if got, err := b.newStagingTester(); got != TesterBuild || err != nil {
		t.Fatalf("a new staging gets tester %q (%v), want build", got, err)
	}
	b.NewStagingTester = TesterGitHub
	if got, err := b.newStagingTester(); got != TesterGitHub || err != nil {
		t.Fatalf("after the switch back a new staging gets tester %q (%v), want github", got, err)
	}
	if tester := b.testerOf(r.s); tester == nil || tester.Kind() != TesterBuild {
		t.Fatal("a build staging in flight left its own tester when the setting changed")
	}
	b.NewStagingTester = TesterBuild
	for _, recorded := range []string{TesterGitHub, ""} {
		tester := b.testerOf(Staging{Tester: recorded})
		if tester == nil || tester.Kind() != TesterGitHub {
			t.Fatalf("staging recorded as %q has tester %v, want the GitHub tester", recorded, tester)
		}
	}
	if tester := (&Bot{}).testerOf(r.s); tester == nil {
		t.Fatal("a build staging with no build tester moved to the GitHub tester")
	}
}

func TestMergeBotBuildTesterChosenWithNoClientStartsNoStaging(t *testing.T) {
	t.Parallel()
	stagings := &buildStagings{}
	b := &Bot{Modes: Modes{"acme/widgets": ModeStage}, Stagings: stagings, NewStagingTester: TesterBuild}
	if got, err := b.newStagingTester(); !errors.Is(err, errBuildTesterMissing) {
		t.Fatalf("the tester of a new staging is %q (%v), want a refusal", got, err)
	}
	moved, err := b.startStaging(context.Background(), "acme/widgets", &outcomeState{})
	if moved || !errors.Is(err, errBuildTesterMissing) {
		t.Fatalf("startStaging = %v, %v; want no staging and the missing tester's reason", moved, err)
	}
}

// A bucket that refuses to read an ended run's results gives an error, and the run is read again,
// until the grace after the last Job's completion, or after its deadline where the manager gives
// no completion time. From then on the run is lost, with the bucket's error as the reason. A bucket
// that answers before then gives the result. The limit is the same for the plan's objects and for
// a part's.
func TestBuildServiceBucketRefusalHasATimeLimit(t *testing.T) {
	t.Parallel()
	refused := errors.New("the bucket refuses the read")
	for _, tc := range []struct {
		name         string
		object       string
		noCompletion bool
		answers      bool
	}{
		{name: "refuses_until_the_limit"},
		{name: "answers_before_the_limit", answers: true},
		{name: "no_completion_time", noCompletion: true},
		{name: "refuses_a_part_object", object: "/" + BuildPartObject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			parts := r.toParts(jobRun{})
			for i, name := range parts {
				r.run(name, jobRun{objects: r.partObjects(i+1, 0, nil)})
			}
			completed := r.now
			grace := r.tester.Settings.EndGrace
			limit := completed.Add(grace)
			if tc.noCompletion {
				for _, name := range append(r.jobsOf(BuildRolePlan), parts...) {
					r.mgr.edit(r.jobName(name), func(j *fakeBuildJob) { j.job.CompletedAt = time.Time{} })
				}
				limit = completed.Add(r.tester.Settings.Deadline + grace)
			}
			r.bkt.refuse(refused, tc.object)
			for _, at := range []time.Time{completed.Add(time.Second), completed.Add(grace - time.Second), limit.Add(-time.Second)} {
				if read, err := r.tester.Read(t.Context(), r.s, r.push, at); !errors.Is(err, refused) {
					t.Fatalf("read at %v: state %v (%s), err %v; want the bucket's refusal before %v", at, read.State, read.Reason, err, limit)
				}
			}
			if lost := r.jr.kinds(BuildJobLost); len(lost) != 0 {
				t.Fatalf("a refusal before the limit lost the run: %+v", lost)
			}
			if tc.answers {
				r.bkt.refuse(nil, "")
				if read, err := r.tester.Read(t.Context(), r.s, r.push, limit.Add(-time.Second)); err != nil || read.State != BuildPassed {
					t.Fatalf("read once the bucket answers: state %v (%s), err %v; want passed", read.State, read.Reason, err)
				}
				return
			}
			read, err := r.tester.Read(t.Context(), r.s, r.push, limit)
			if err != nil {
				t.Fatalf("read at the limit %v: %v", limit, err)
			}
			wantNoResult(t, read, refused.Error())
			if lost := r.jr.kinds(BuildJobLost); len(lost) != 1 || !strings.Contains(lost[0].Reason, refused.Error()) {
				t.Fatalf("lost events = %+v; want one that gives the bucket's refusal", lost)
			}
		})
	}
}

type hangingBucket struct {
	BuildBucket
	during func()
	used   atomic.Bool
}

func (b *hangingBucket) Read(ctx context.Context, object string, generation, limit int64) ([]byte, bool, error) {
	if b.used.CompareAndSwap(false, true) {
		b.during()
		return nil, false, errors.New("the read did not end within its limit")
	}
	return b.BuildBucket.Read(ctx, object, generation, limit)
}

// A read that ends at its limit after the run's limit loses the run only if the journal still holds
// what the read started from. Another worker may have stepped the same run while the read waited:
// it started the parts, or it recorded the result. The slow read then gives its error, and the
// next step reads the journal again.
func TestASlowReadDoesNotLoseTheRunAnotherWorkerMovedOn(t *testing.T) {
	t.Parallel()
	for _, whole := range []bool{false, true} {
		name := map[bool]string{false: "the_other_worker_started_the_parts", true: "the_other_worker_recorded_the_pass"}[whole]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			if whole {
				for i, part := range r.toParts(jobRun{}) {
					r.run(part, jobRun{objects: r.partObjects(i+1, 0, nil)})
				}
			} else {
				r.read()
				r.run(r.jobsOf(BuildRolePlan)[0], jobRun{objects: r.planObjects()})
			}
			at := r.now.Add(r.tester.Settings.EndGrace + time.Minute)
			slow := r.tester
			other := &BuildTester{Settings: slow.Settings, Manager: slow.Manager, Workers: slow.Workers, Bucket: slow.Bucket,
				Journal: slow.Journal, Clock: slow.Clock, PublishTargetReports: slow.PublishTargetReports}
			var state BuildReadState
			slow.Bucket = &hangingBucket{BuildBucket: slow.Bucket, during: func() {
				read, err := other.Read(t.Context(), r.s, r.push, at.Add(StagingInterval))
				if err != nil {
					t.Errorf("the other worker's read: %v", err)
				}
				state = read.State
				if err := other.recordBuildResult(t.Context(), r.s, r.push.N, read.forDecision(), at.Add(StagingInterval), false); err != nil {
					t.Errorf("the other worker's record: %v", err)
				}
			}}
			read, err := slow.Read(t.Context(), r.s, r.push, at)
			t.Logf("other worker: state=%v, parts=%d, results=%d; slow worker: state=%v reason=%q err=%v",
				state, len(r.jobsOf(BuildRolePart)), len(r.jr.kinds(BuildResult)), read.State, read.Reason, err)
			if lost := r.jr.kinds(BuildJobLost); len(lost) != 0 || read.State == BuildNoResult {
				t.Fatalf("the slow worker lost a run that the other worker had moved on: %d loss rows", len(lost))
			}
		})
	}
}
