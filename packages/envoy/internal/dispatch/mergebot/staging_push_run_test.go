package mergebot_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// stagingPush is one push the staging worker sent: GitHub starts ci.yaml's push run on its branch.
type stagingPush struct {
	repo, ref, base string
}

// stagingPushRuns is GitHub's push trigger for a staging rig: the nth push the worker sent starts
// run n*100 on its branch, which ends as its jobs in reads do, unless the test sets the run's end:
// ended for one run, or completed and conclusion for every run. foreign lists, beside each, a run
// of another bot branch at the same commit, which is never the staging's.
type stagingPushRuns struct {
	calls      []stagingPush
	conclusion string
	completed  bool
	ended      map[int64]string // a run's own conclusion, which ends it whatever completed says
	foreign    bool
}

// foreignPushRun is a push run at the staging's commit on another bot branch.
var foreignPushRun = mergebot.StagingRun{GroupRun: mergebot.GroupRun{ID: 50, Attempt: 1, Completed: true, Conclusion: "success"},
	Branch: "automation/merge-bot/019404f0-0000-7000-8000-0000000000ff/1"}

func pushStagingRig(t *testing.T) (*stagingRig, *stagingPushRuns) {
	t.Helper()
	r := newStagingRig(t)
	return r, r.d
}

// restartStagingBot is a fresh process over the same records, worker and GitHub.
func restartStagingBot(r *stagingRig) {
	r.b = &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s,
		StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller, Log: r.b.Log}
}

// pushJobs is a staging push run's verdict and public scan at the staging head, ci-ok with
// conclusion.
func pushJobs(conclusion string) []mergebot.RunJob {
	return []mergebot.RunJob{
		{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: conclusion},
		{Name: mergebot.PrivateNamesCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
	}
}

// pushRedJobs is a failed staging push run of ci.yaml at the staging head: its ci-ok and a test
// shard failed, the shard in the step that runs the selected groups.
func pushRedJobs() []mergebot.RunJob {
	return []mergebot.RunJob{
		{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: mergebot.PrivateNamesCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: "test-arm64 (1)", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1, FailedInGroupsStep: true},
	}
}

// A failed staging push run is judged by its failed targets: the one member whose change reaches
// the failed test leaves with that test named, and the rest go on without it. A bot that splits
// every failed run in halves fails here.
func TestStagingPushRunAMemberWhoseOwnTestFailedLeaves(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = pushRedJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	r.step(t)
	s := r.first(t)
	left := recoveryLeft(t, r)
	if s.Verdict != mergebot.StagingLeaves || len(s.Pushes) != 1 || len(d.calls) != 1 || len(left) != 1 ||
		left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure || left[0].Test != "//pkg:x_test" || left[0].Run != 100 {
		t.Fatalf("a failed push run did not leave the member its test named: staging=%+v left=%+v; %s", s, left, r.logs.String())
	}
}

// A failed staging push run whose failure is outside every member but beside a cancelled job runs
// the same group again; it neither lands on nor splits a run that a cancellation left incomplete.
func TestStagingPushRunACancelledJobRunsTheGroupAgain(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = append(pushRedJobs(), mergebot.RunJob{Name: "stopped sibling", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"})
	file := []byte(`{"version":1,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[".github/workflows"],"packages":["","unrelated"],"targets":[{"label":"//unrelated:y_test","status":"FAILED","inputs":["unrelated/BUILD.bazel","unrelated/y.go"]}]}`)
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(file), Cancelled: true}
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	// One step ends at its transition limit with the second push intended; the next sends it.
	r.step(t)
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushRunsAgain || s.Verdict != "" || s.SHA != "sha" ||
		len(d.calls) != 2 || d.calls[1].ref != s.Pushes[1].Ref || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("a failure beside a cancelled job did not run the group again: pushes=%+v staging=%+v; %s", d.calls, s, r.logs.String())
	}
}

// The staging's run is the push run on its own branch: a run at the same commit on another bot
// branch is never bound, even listed first with a lower id, and a restart binds no other run.
func TestStagingPushRunBindsTheRunOfItsOwnBranchAndResumesIt(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.foreign = true
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.g.jobs[foreignPushRun.ID] = pushJobs("success")
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Pushes[0].Run != 100 || s.Verdict != "" {
		t.Fatalf("expected the push's run to remain in flight: %+v; %s", s, r.logs.String())
	}
	if want := []stagingPush{{stagingRepo, s.Pushes[0].Ref, s.BaseSHA}}; !reflect.DeepEqual(d.calls, want) {
		t.Fatalf("pushes = %+v; want %+v", d.calls, want)
	}
	restartStagingBot(r)
	r.step(t)
	if got := r.first(t); len(d.calls) != 1 || got.Pushes[0].Run != 100 || got.Verdict != "" {
		t.Fatalf("restart pushed again or substituted the run: pushes=%+v staging=%+v", d.calls, got)
	}
	d.completed, d.conclusion = true, "success"
	r.g.jobs[100] = pushJobs("success")
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingPassed || got.Pushes[0].Run != 100 || len(d.calls) != 1 {
		t.Fatalf("the push run did not pass: pushes=%+v staging=%+v; %s", d.calls, got, r.logs.String())
	}
}

// Only the push run's own ci-ok passes it: a missing one, the names of the retired dispatch route,
// and an unfinished one do not, whatever another branch's run shows.
func TestStagingPushRunRequiresItsOwnCIOK(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		jobs []mergebot.RunJob
	}{
		{"missing", nil},
		{"dispatch_route_gates", []mergebot.RunJob{{Name: "ci-ok (dispatch)", HeadSHA: "sha", Status: "completed", Conclusion: "success"}, {Name: "private-names (dispatch)", HeadSHA: "sha", Status: "completed", Conclusion: "success"}}},
		{"in_progress", []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, d := pushStagingRig(t)
			d.completed, d.conclusion, d.foreign = true, "success", true
			r.g.jobs[100] = tc.jobs
			r.g.jobs[foreignPushRun.ID] = pushJobs("success")
			r.step(t)
			if s := r.first(t); s.Verdict == mergebot.StagingPassed || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
				t.Fatalf("unrelated or missing ci-ok passed: %+v", s)
			}
		})
	}
}

// A push run whose private-names failed while its ci-ok passed is one GitHub ended failed: the
// staging is red, never passed, though judgeRun's ci-ok verdict alone would be green.
func TestStagingPushRunAFailedPrivateNamesTurnsTheStagingRed(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: mergebot.PrivateNamesCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
	}
	r.step(t)
	s := r.first(t)
	if s.Verdict == mergebot.StagingPassed || s.Verdict == "" || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
		t.Fatalf("a run ended failed by its private-names was not red: %+v; %s", s, r.logs.String())
	}
	// The control: the same jobs in a run GitHub ended in success pass.
	r2, d2 := pushStagingRig(t)
	d2.ended = map[int64]string{100: "success"}
	r2.g.jobs[100] = pushJobs("success")
	r2.step(t)
	if s := r2.first(t); s.Verdict != mergebot.StagingPassed {
		t.Fatalf("control: a green push run did not pass: %+v", s)
	}
}

func TestStagingPushRunRequiresCIOKAtItsStagingHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head string
		pass       bool
	}{
		{"other_head", "other", false},
		{"missing_head", "", false},
		{"staging_head", "sha", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, d := pushStagingRig(t)
			r.g.keepHeads = true
			d.completed, d.conclusion = true, "success"
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: tc.head, Status: "completed", Conclusion: "success"}, {Name: mergebot.PrivateNamesCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"}}
			r.step(t)
			s := r.first(t)
			if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || (s.Verdict == mergebot.StagingPassed) != tc.pass {
				t.Fatalf("check head %q: staging=%+v; want pass=%t; %s", tc.head, s, tc.pass, r.logs.String())
			}
		})
	}
}

func TestStagingPushRunCancellationRecoversSameMembers(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	before := r.first(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "test-arm64 (1)", Status: "completed", Conclusion: "cancelled"}}
	r.step(t)
	after := r.first(t)
	if len(after.Pushes) != 2 || after.Pushes[1].Reason != mergebot.PushOutsideCancel || after.SHA != before.SHA || !reflect.DeepEqual(after.Members, before.Members) || after.Verdict != "" || len(recoveryLeft(t, r)) != 0 || len(d.calls) != 2 || d.calls[1].ref != after.Pushes[1].Ref {
		t.Fatalf("outside cancellation did not recover: pushes=%+v staging=%+v", d.calls, after)
	}
}

func TestStagingPushRunMissingRunUsesStartTimeoutRecovery(t *testing.T) {
	t.Parallel()
	r, _ := pushStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	before := r.first(t)
	if len(before.Pushes) != 1 || before.Pushes[0].SentAt.IsZero() {
		t.Fatalf("initial push was not sent: %+v", before)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where staging=$1 and n=1`, before.ID); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	after := r.first(t)
	if len(after.Pushes) != 2 || after.Pushes[1].Reason != mergebot.PushOutsideCancel || after.Cancels["start"] != 1 || after.Verdict != "" || after.SHA != before.SHA || !reflect.DeepEqual(after.Members, before.Members) || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("missing run did not recover after grace: %+v", after)
	}
}

func TestStagingPushRunTimedOutJobSplitsWithoutRetry(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.completed, d.conclusion = true, "failure"
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}, {Name: "slow test", Status: "completed", Conclusion: "timed_out"}}
	r.step(t)
	s := r.first(t)
	if s.Verdict != mergebot.StagingSplits || len(s.Pushes) != 1 || len(s.Cancels) != 0 || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("job timeout did not keep unknown-cause split: %+v; %s", s, r.logs.String())
	}
}

type unreadablePushRunFailures struct{ mergebot.StagingReads }

func (unreadablePushRunFailures) FailedTargets(context.Context, string, mergebot.GroupRun) (mergebot.RunFailures, error) {
	return mergebot.RunFailures{}, errors.New("failed-target evidence unavailable")
}

func requirePushRunUnknownSplit(t *testing.T, r *stagingRig) {
	t.Helper()
	s := r.first(t)
	if s.Verdict != mergebot.StagingSplits || len(s.Pushes) != 1 || len(s.Pushes[0].Retry) != 0 || len(s.Retried) != 0 || len(s.Cancels) != 0 || !reflect.DeepEqual(s.Halves, [][]int{{1, 2}, {3, 4}}) || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("the push run did not split without retry or attribution: %+v; %s", s, r.logs.String())
	}
	var verdict string
	var named, tests int
	err := r.p.QueryRow(t.Context(), `select verdict,cardinality(named),cardinality(tests) from merge_bot_run_causes where repo=$1 and run=100 and attempt=1`, stagingRepo).Scan(&verdict, &named, &tests)
	if err != nil || verdict != "unknown" || named != 0 || tests != 0 {
		t.Fatalf("run cause = %q, named=%d tests=%d, err=%v", verdict, named, tests, err)
	}
}

// A setup-only failure of a staging push run runs the same commit again, under the cancel bound:
// it says nothing about the members. A bot that splits a failed run in halves fails here.
func TestStagingPushRunSetupFailureRunsAgain(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 501, Name: "setup shard", Status: "completed", Conclusion: "failure", Steps: 2, FailedSteps: 1, FailedInSetupStep: true}}
	r.g.failures[100] = mergebot.RunFailures{Jobs: []mergebot.FailedJob{{CheckRunID: 501, Name: "setup shard", SetupOnly: true}}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels["setup shard"] != 1 || s.Verdict != "" ||
		s.SHA != "sha" || len(d.calls) != 2 || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("a setup failure did not run the group again: pushes=%+v staging=%+v; %s", d.calls, s, r.logs.String())
	}
}

// A failed staging push run whose failed-target evidence cannot be read waits for it: it neither
// splits nor passes on a run it has not judged.
func TestStagingPushRunWaitsForUnreadableFailedTargets(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 501, Name: "setup shard", Status: "completed", Conclusion: "failure", Steps: 2, FailedSteps: 1, FailedInSetupStep: true}}
	r.b.StagingGitHub = unreadablePushRunFailures{r.g}
	r.step(t)
	s := r.first(t)
	var causes int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_run_causes where repo=$1`, stagingRepo).Scan(&causes); err != nil {
		t.Fatal(err)
	}
	if s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 || causes != 0 || len(d.calls) != 1 {
		t.Fatalf("unread failure evidence was judged: causes=%d staging=%+v; %s", causes, s, r.logs.String())
	}
}

func TestStagingPushRunCancelledRunWithTimedOutJobSplits(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.completed, d.conclusion = true, "cancelled"
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: "slow test", Status: "completed", Conclusion: "timed_out"},
		{Name: "cancelled sibling", Status: "completed", Conclusion: "cancelled"},
	}
	r.step(t)
	requirePushRunUnknownSplit(t, r)
}
