package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type buildStagings struct {
	StagingStore
	ended                []StagingVerdict
	unknown              []string
	pushes               []StagingPush
	cancels              map[string]int
	left                 [][]StagingLeft
	followers, discarded []string
	failEnds             int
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

func (s *buildStagings) EndUnknownStaging(_ context.Context, _ string, _ uuid.UUID, _ int, _ int64, reason, _ string) (bool, error) {
	s.unknown = append(s.unknown, reason)
	return true, nil
}

func (s *buildStagings) ObserveCancels(_ context.Context, _ string, _ uuid.UUID, _ int, _ int64, works []string) (map[string]int, bool, error) {
	if s.cancels == nil {
		s.cancels = map[string]int{}
	}
	for _, w := range works {
		s.cancels[w]++
	}
	return s.cancels, true, nil
}

func (s *buildStagings) IntendPush(_ context.Context, _ string, _ uuid.UUID, _ int, _ int64, push StagingPush) (bool, error) {
	s.pushes = append(s.pushes, push)
	return true, nil
}

func (r *buildRig) bot() (*Bot, *buildStagings) {
	stagings := &buildStagings{}
	return &Bot{Modes: Modes{r.s.Repo: ModeStage}, Stagings: stagings, BuildTester: r.tester, NewStagingTester: TesterBuild}, stagings
}

func (r *buildRig) stepBot(b *Bot) {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	tester := b.testerOf(r.s)
	if tester == nil {
		r.t.Fatalf("a staging of tester %q has no tester to step it", r.s.Tester)
	}
	if _, err := tester.step(r.ctx, b, r.s, r.push, r.now, &causeCache{}); err != nil {
		r.t.Fatalf("step: %v", err)
	}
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

// TestMergeBotBuildServiceRun is c-build-recovery: each end of a run in "What counts as a
// result", and each limit at its boundary.
func TestMergeBotBuildServiceRun(t *testing.T) {
	t.Parallel()
	failedLabel := "//a:a_test"
	t.Run("passed", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		if read := r.partsRun(nil); read.State != BuildPassed {
			t.Fatalf("state %v (%s), want passed", read.State, read.Reason)
		}
		b, stagings := r.bot()
		r.stepBot(b)
		if !slices.Equal(stagings.ended, []StagingVerdict{StagingPassed}) {
			t.Fatalf("the staging ended %v, want passed so that the group lands", stagings.ended)
		}
		results, evidence := r.jr.kinds(BuildResult), r.jr.kinds(BuildEvidence)
		if len(results) != 1 || results[0].Result != "passed" || len(evidence) != 3 || evidence[1].Digest == "" || len(evidence[1].Objects) != 3 || evidence[1].GroupExit != "0 0" {
			t.Fatalf("results %+v, evidence %+v: want the pass and each Job's manifest recorded", results, evidence)
		}
	})
	t.Run("parts_on_different_workers", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		read := r.partsRun(map[int]jobRun{1: {worker: rigSecondWorker}})
		if read.State != BuildPassed {
			t.Fatalf("parts admitted on different workers: state %v (%s), want passed", read.State, read.Reason)
		}
	})
	t.Run("admitted_to_an_unknown_worker", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		read := r.lostRun(jobRun{worker: "unknown-worker"})
		wantNoResult(t, read, `no endpoint for worker "unknown-worker"`)
	})
	t.Run("failed_test_exit0", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		read := r.partsRun(map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{failedLabel: "failed"})}})
		if read.State != BuildFailed || len(read.Failures.Jobs) != 1 {
			t.Fatalf("state %v (%s), %d failed parts; want a failure of one part", read.State, read.Reason, len(read.Failures.Jobs))
		}
		b, stagings := r.bot()
		r.stepBot(b)
		if len(stagings.pushes) != 0 || len(stagings.cancels) != 0 || len(stagings.ended)+len(stagings.unknown) != 1 {
			t.Fatalf("pushes %v, cancels %v, ends %v %v: want R5's one verdict, no run again", stagings.pushes, stagings.cancels, stagings.ended, stagings.unknown)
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
	})
	t.Run("failed_unknown", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.s.Members = r.s.Members[:1]
		read := r.partsRun(map[int]jobRun{1: {objects: r.partObjects(1, 3, map[string]string{failedLabel: "failed"})}})
		if read.State != BuildFailed {
			t.Fatalf("state %v (%s), want a failure", read.State, read.Reason)
		}
		b, stagings := r.bot()
		r.stepBot(b)
		if len(stagings.unknown) != 1 || len(stagings.pushes) != 0 {
			t.Fatalf("unknown ends %v, pushes %v: want R5's unknown cause for a one-member unit", stagings.unknown, stagings.pushes)
		}
	})
	for _, tc := range []struct {
		name, want string
		read       func(r *buildRig) BuildRead
	}{
		{"launcher_failed_job", "ended Failed (PodFailurePolicy)", func(r *buildRig) BuildRead {
			return r.lostRun(jobRun{end: "failed:PodFailurePolicy"})
		}},
		{"evicted", "ended Failed", func(r *buildRig) BuildRead {
			return r.lostRun(jobRun{pods: []runPod{{fails: true}, {publishes: true}}, end: "failed:PodFailurePolicy"})
		}},
		{"deadline", "ended Failed (DeadlineExceeded)", func(r *buildRig) BuildRead {
			return r.lostRun(jobRun{end: "failed:DeadlineExceeded"})
		}},
		{"killed", "ended Failed", func(r *buildRig) BuildRead {
			return r.lostRun(jobRun{end: "failed:PodFailurePolicy", message: func(string) string { return "" }})
		}},
		{"refused", "refused the create", func(r *buildRig) BuildRead {
			r.mgr.refuse = true
			r.read()
			return r.read()
		}},
		{"job_gone", "no Job with its run token", func(r *buildRig) BuildRead {
			r.read()
			plan := r.jobName(r.jobsOf(BuildRolePlan)[0])
			r.mgr.mu.Lock()
			delete(r.mgr.jobs, plan)
			r.mgr.mu.Unlock()
			return r.read()
		}},
		{"evidence_off_plan", "share is not the plan's", func(r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			objects := r.partObjects(1, 0, nil)
			off := r.partObjects(2, 0, nil)
			objects[BuildPartObject] = []byte(strings.Replace(string(objects[BuildPartObject]), `"part":1`, `"part":1`, 1))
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
	t.Run("admitted_at_59", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		r.now = r.now.Add(59 * time.Minute)
		if read := r.read(); read.State != BuildPending {
			t.Fatalf("a Job not yet admitted at 59 minutes: state %v (%s), want the run to wait", read.State, read.Reason)
		}
		r.run(r.jobsOf(BuildRolePlan)[0], jobRun{objects: r.planObjects()})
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
	t.Run("admitted_without_timestamp", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan, rigWorker)
		r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) { j.workload.AdmittedAt = time.Time{} })
		wantNoResult(t, r.read(), "gives no admission timestamp")
	})
	t.Run("workload_disappears_after_admission", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan, rigWorker)
		if read := r.read(); read.State != BuildPending {
			t.Fatalf("admitted plan = %+v, want pending", read)
		}
		r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) {
			j.workloadMissing = true
			j.job.Complete = true
		})
		wantNoResult(t, r.read(), "the manager Workload is gone after admission")
	})
	t.Run("end_at_14_after_deadline", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan, rigWorker)
		r.read()
		r.now = r.now.Add(r.tester.Settings.Deadline + 14*time.Minute)
		if read := r.read(); read.State != BuildPending {
			t.Fatalf("14 minutes after the deadline: state %v (%s), want the run to wait", read.State, read.Reason)
		}
	})
	t.Run("no_end_at_16_after_deadline", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.admit(plan, rigWorker)
		r.read()
		r.now = r.now.Add(r.tester.Settings.Deadline + 16*time.Minute)
		wantNoResult(t, r.read(), "no terminal condition")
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
	t.Run("no_worker_copy_after_deadline", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) {
			j.workload = BuildWorkload{Admitted: true, AdmittedAt: r.now, Cluster: rigWorker}
		})
		r.read()
		r.now = r.now.Add(r.tester.Settings.Deadline + 16*time.Minute)
		wantNoResult(t, r.read(), "no terminal condition")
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
		if _, err := r.tester.step(r.ctx, b, r.s, r.push, r.now, &causeCache{}); err == nil {
			t.Fatal("the cut-off end reported no error")
		}
		r.restart(newFakeManager())
		b.BuildTester = r.tester
		r.stepBot(b)
		if !slices.Equal(stagings.ended, []StagingVerdict{StagingPassed}) || len(stagings.pushes) != 0 {
			t.Fatalf("after the restart the staging ended %v with pushes %v, want the recorded pass", stagings.ended, stagings.pushes)
		}
	})
	t.Run("failed_readable_incomplete_alone", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.s.Members = r.s.Members[:1]
		objects := r.partObjects(1, 3, map[string]string{failedLabel: "failed"})
		objects[BuildFailedObject] = []byte(`{"version":2,"complete":false,"targets_only":true,"oom_kills":{"machine":0,"cgroup":0},` +
			`"global_names":[],"global_suffixes":[],"global_dirs":[],"packages":[],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":[]}]}`)
		if read := r.partsRun(map[int]jobRun{1: {objects: objects}}); read.State != BuildFailed {
			t.Fatalf("state %v (%s), want a failure", read.State, read.Reason)
		}
		b, stagings := r.bot()
		r.stepBot(b)
		if !slices.Equal(stagings.ended, []StagingVerdict{StagingLeaves}) || len(stagings.left[0]) != 1 || stagings.left[0][0].Reason != LeftFailedAlone {
			t.Fatalf("ends %v, left %+v, unknown %v: want the member to depart as failed alone", stagings.ended, stagings.left, stagings.unknown)
		}
	})
	t.Run("failed_target_file_disagrees_with_bep", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		objects := r.partObjects(1, 3, map[string]string{failedLabel: "failed"})
		objects[BuildFailedObject] = []byte(`{
			"version": 2,
			"complete": true,
			"leg_defects": [],
			"oom_kills": {"machine": 0, "cgroup": 0},
			"global_names": ["MODULE.bazel"],
			"global_suffixes": [".bzl"],
			"global_dirs": [],
			"packages": ["", "a", "b"],
			"targets": [{"label": "//b:b_test", "status": "FAILED", "inputs": ["b/BUILD.bazel", "b/b_test.sh"]}]
		}`)
		read := r.partsRun(map[int]jobRun{1: {objects: objects}})
		if read.State != BuildNoResult {
			t.Fatalf("state %v (%s), want no result when failed-targets.json disagrees with the part's BEP", read.State, read.Reason)
		}
	})
	t.Run("bep_failed_configuration_then_passed_exit3", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		objects := r.partObjects(1, 3, nil)
		label := r.plan().Parts[0].Targets[0]
		objects[BuildBEPObject] = []byte(fmt.Sprintf(`{"id":{"testSummary":{"label":%q,"configuration":{"id":"a"}}},"testSummary":{"overallStatus":"FAILED"}}`+"\n"+
			`{"id":{"testSummary":{"label":%q,"configuration":{"id":"b"}}},"testSummary":{"overallStatus":"PASSED"}}`+"\n", label, label) + bepEnd(3))
		if read := r.partsRun(map[int]jobRun{1: {objects: objects}}); read.State != BuildFailed {
			t.Fatalf("state %v (%s), want the failure to reach R5", read.State, read.Reason)
		}
	})
	t.Run("complete_between_reads", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		plan := r.jobsOf(BuildRolePlan)[0]
		job := r.admit(plan, rigWorker)
		pod := BuildPod{Name: plan + "-pod", UID: "uid-" + plan + "-pod", OwnerUID: job.UID, Phase: "Running"}
		r.observePod(plan, rigWorker, pod)
		r.read()
		objects := r.planObjects()
		m := buildManifest{Pod: pod.Name, PodUID: pod.UID, JobUID: job.UID, Commit: r.s.SHA, TargetsSHA256: r.plan().TargetsSHA256}
		gen := r.bkt.write(r.tester.Settings.object(plan, BuildPlanObject), objects[BuildPlanObject])
		m.Objects = []buildManifestObject{{Name: BuildPlanObject, Generation: gen, Size: int64(len(objects[BuildPlanObject])), SHA256: sha256Hex(objects[BuildPlanObject])}}
		data := mustJSON(m)
		r.bkt.write(r.tester.Settings.object(plan, BuildManifestObject), data)
		r.bkt.write(r.tester.Settings.object(plan, BuildClaimObject), []byte(pod.Name+" 2026-12-25T12:00:00Z"))
		r.mgr.afterGet = func(name string) {
			if name != job.Name {
				return
			}
			r.mgr.afterGet = nil
			ended := pod
			ended.Phase = "Succeeded"
			ended.Ended = []BuildContainerEnd{{Name: buildTestContainer, Message: "LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=" + sha256Hex(data) + "\n"}}
			r.observePod(plan, rigWorker, ended)
			r.mgr.edit(name, func(j *fakeBuildJob) { j.job.Complete, j.job.CompletedAt = true, r.now })
		}
		if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 0 {
			t.Fatalf("the pass that saw the Job running: state %v (%s), %d part Jobs, want it to wait", read.State, read.Reason, len(r.jobsOf(BuildRolePart)))
		}
		if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 2 {
			t.Fatalf("the next pass: state %v (%s), %d part Jobs; want the plan taken", read.State, read.Reason, len(r.jobsOf(BuildRolePart)))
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
}

// TestMergeBotBuildServiceCreate covers a create with no answer while another sender's Job of
// the same name and token is present: no delete reaches the manager, and the staging runs again
// under a new name.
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

// TestMergeBotBuildServiceTester covers the tester of each staging: a staging keeps the tester
// that started it, and a change of the setting takes effect at the next staging.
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
	if tester := b.testerOf(Staging{Tester: TesterGitHub}); tester != nil {
		t.Fatalf("a GitHub staging went to tester %q", tester.Kind())
	}
	if tester := (&Bot{}).testerOf(r.s); tester == nil {
		t.Fatal("a build staging with no build tester moved to the GitHub tester")
	}
}

// TestMergeBotBuildTesterChosenWithNoClientStartsNoStaging: a bot set to the build-service tester
// with no build-service tester refuses to start a staging, with its reason, and never starts one
// on GitHub's tester in its place.
func TestMergeBotBuildTesterChosenWithNoClientStartsNoStaging(t *testing.T) {
	t.Parallel()
	stagings := &buildStagings{}
	b := &Bot{Modes: Modes{"acme/widgets": ModeStage}, Stagings: stagings, NewStagingTester: TesterBuild}
	if got, err := b.newStagingTester(); !errors.Is(err, errBuildTesterMissing) {
		t.Fatalf("the tester of a new staging is %q (%v), want a refusal", got, err)
	}
	// The stand-in store panics on any call: the refusal comes before the staging's reads.
	moved, err := b.startStaging(context.Background(), "acme/widgets", &outcomeState{})
	if moved || !errors.Is(err, errBuildTesterMissing) {
		t.Fatalf("startStaging = %v, %v; want no staging and the missing tester's reason", moved, err)
	}
}
