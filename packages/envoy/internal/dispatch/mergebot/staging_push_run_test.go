package mergebot_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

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

var foreignPushRun = mergebot.StagingRun{GroupRun: mergebot.GroupRun{ID: 50, Attempt: 1, Completed: true, Conclusion: "success"},
	Branch: "automation/merge-bot/019404f0-0000-7000-8000-0000000000ff/1"}

func pushStagingRig(t *testing.T) (*stagingRig, *stagingPushRuns) {
	t.Helper()
	r := newStagingRig(t)
	return r, r.d
}

func restartStagingBot(r *stagingRig) {
	r.b = &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s,
		StagingGitHub: r.g, StagingConfig: r.b.StagingConfig, Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller, Log: r.b.Log}
}

func pushJobs(conclusion string) []mergebot.RunJob {
	return []mergebot.RunJob{
		{Name: contracts.CIOKJob, HeadSHA: "sha", Status: "completed", Conclusion: conclusion},
		{Name: "private-names", HeadSHA: "sha", Status: "completed", Conclusion: "success"},
	}
}

func pushRedJobs() []mergebot.RunJob {
	return []mergebot.RunJob{
		{Name: contracts.CIOKJob, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: "private-names", HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: "test-arm64 (1)", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1, FailedInGroupsStep: true},
	}
}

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

func TestStagingPushRunACancelledJobRunsTheGroupAgain(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = append(pushRedJobs(), mergebot.RunJob{Name: "stopped sibling", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"})
	file := []byte(`{"version":2,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[".github/workflows"],"packages":["","unrelated"],"targets":[{"label":"//unrelated:y_test","status":"FAILED","inputs":["unrelated/BUILD.bazel","unrelated/y.go"]}]}`)
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(file), Cancelled: true}
	r.g.jobs[200] = []mergebot.RunJob{{Name: contracts.CIOKJob, Status: "in_progress"}}
	r.step(t)
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushRunsAgain || s.Verdict != "" || s.SHA != "sha" ||
		len(d.calls) != 2 || d.calls[1].ref != s.Pushes[1].Ref || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("a failure beside a cancelled job did not run the group again: pushes=%+v staging=%+v; %s", d.calls, s, r.logs.String())
	}
}

func TestStagingPushRunBindsTheRunOfItsOwnBranchAndResumesIt(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.foreign = true
	r.g.jobs[100] = []mergebot.RunJob{{Name: contracts.CIOKJob, Status: "in_progress"}}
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

func TestStagingPushRunRequiresItsOwnCIOK(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		jobs []mergebot.RunJob
	}{
		{"missing", nil},
		{"dispatch_route_gates", []mergebot.RunJob{{Name: "ci-ok (dispatch)", HeadSHA: "sha", Status: "completed", Conclusion: "success"}, {Name: "private-names (dispatch)", HeadSHA: "sha", Status: "completed", Conclusion: "success"}}},
		{"in_progress", []mergebot.RunJob{{Name: contracts.CIOKJob, Status: "in_progress"}}},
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

// The report job publishes the run's results and runs no test of the group. A run that failed in
// that job alone lands the staging, and the failed run is recorded as the staging's run cause.
func TestStagingPushRunLandsWhenTheReportJobAloneFailed(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	r.b.StagingConfig.ReportJob = "report"
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: contracts.CIOKJob, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: "private-names", HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: "report", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
	}
	r.step(t)
	s := r.first(t)
	if s.Verdict != mergebot.StagingLands || len(s.Pushes) != 1 || len(s.Cancels) != 0 || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("a run failed in its report job alone did not land: %+v; %s", s, r.logs.String())
	}
	var verdict, reportJob, reportConclusion string
	err := r.p.QueryRow(t.Context(), `select verdict, coalesce(report_job,''), coalesce(report_conclusion,'')
		from merge_bot_run_causes where repo=$1 and run=100 and attempt=1`, stagingRepo).Scan(&verdict, &reportJob, &reportConclusion)
	if err != nil || verdict != "lands" {
		t.Fatalf("run cause = %q, err=%v; want the failed run recorded as lands", verdict, err)
	}
	if reportJob != "report" || reportConclusion != "failure" {
		t.Fatalf("run cause names the report job %q concluded %q; want report, failure", reportJob, reportConclusion)
	}
}

// A cancelled report job asks for no new push of the group: the publisher's job runs no test of
// it. The staging lands on the single job's result.
func TestStagingPushRunACancelledReportJobDoesNotRunTheGroupAgain(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	r.b.StagingConfig.ReportJob = "report"
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: contracts.CIOKJob, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: "report", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"},
	}
	r.step(t)
	s := r.first(t)
	if s.Verdict != mergebot.StagingLands || len(s.Pushes) != 1 || len(s.Cancels) != 0 || len(d.calls) != 1 {
		t.Fatalf("a cancelled report job did not land the staging: pushes=%+v staging=%+v; %s", d.calls, s, r.logs.String())
	}
}

// Only the one configured job is read this way. A second failed job carries evidence about the
// group's own tests, so the staging stays red with the report job's failure beside it.
func TestStagingPushRunAThirdFailedJobKeepsTheStagingRed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		job  mergebot.RunJob
	}{
		{"another job", mergebot.RunJob{Name: "lint", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}},
		{"a matrix entry of the report job", mergebot.RunJob{Name: "report (1)", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, d := pushStagingRig(t)
			r.b.StagingConfig.ReportJob = "report"
			d.ended = map[int64]string{100: "failure"}
			r.g.jobs[100] = []mergebot.RunJob{
				{Name: contracts.CIOKJob, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
				{Name: "report", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
				tc.job,
			}
			r.step(t)
			s := r.first(t)
			if s.Verdict == mergebot.StagingLands || s.Verdict == mergebot.StagingPassed || s.Verdict == "" {
				t.Fatalf("a second failed job landed the staging: %+v; %s", s, r.logs.String())
			}
		})
	}
}

// The failed report job takes nothing away from the members' own checks. A member whose own
// checks were not read holds the staging as it does under any other run, so the group does not
// land and does not split.
func TestStagingPushRunReportFailureStillHoldsAMemberWithoutItsChecks(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	r.b.StagingConfig.ReportJob = "report"
	r.readiness.Snapshot.PullRequests[0].Unread = []string{mergewindow.UnreadChecks}
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: contracts.CIOKJob, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: "report", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
	}
	r.step(t)
	if s := r.first(t); s.Verdict != mergebot.StagingNotReady {
		t.Fatalf("a member without its own checks was not held: %+v; %s", s, r.logs.String())
	}
}

func TestStagingPushRunAFailedPrivateNamesTurnsTheStagingRed(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: contracts.CIOKJob, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: "private-names", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
	}
	r.step(t)
	s := r.first(t)
	if s.Verdict == mergebot.StagingPassed || s.Verdict == "" || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
		t.Fatalf("a run ended failed by its private-names was not red: %+v; %s", s, r.logs.String())
	}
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
			r.g.jobs[100] = []mergebot.RunJob{{Name: contracts.CIOKJob, HeadSHA: tc.head, Status: "completed", Conclusion: "success"}, {Name: "private-names", HeadSHA: "sha", Status: "completed", Conclusion: "success"}}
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
	r.g.jobs[100] = []mergebot.RunJob{{Name: contracts.CIOKJob, Status: "in_progress"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: contracts.CIOKJob, Status: "in_progress"}}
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
	r.g.jobs[100] = []mergebot.RunJob{{Name: contracts.CIOKJob, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}, {Name: "slow test", Status: "completed", Conclusion: "timed_out"}}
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
	if s.Verdict != mergebot.StagingSplits || len(s.Pushes) != 1 || s.Pushes[0].HasRetry || len(s.Retried) != 0 || len(s.Cancels) != 0 || !reflect.DeepEqual(s.Halves, [][]int{{1, 2}, {3, 4}}) || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("the push run did not split without retry or attribution: %+v; %s", s, r.logs.String())
	}
	var verdict string
	var named, tests int
	err := r.p.QueryRow(t.Context(), `select verdict,cardinality(named),cardinality(tests) from merge_bot_run_causes where repo=$1 and run=100 and attempt=1`, stagingRepo).Scan(&verdict, &named, &tests)
	if err != nil || verdict != "unknown" || named != 0 || tests != 0 {
		t.Fatalf("run cause = %q, named=%d tests=%d, err=%v", verdict, named, tests, err)
	}
}

func TestStagingPushRunSetupFailureRunsAgain(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 501, Name: "setup shard", Status: "completed", Conclusion: "failure", Steps: 2, FailedSteps: 1, FailedInSetupStep: true}}
	r.g.failures[100] = mergebot.RunFailures{Jobs: []mergebot.FailedJob{{CheckRunID: 501, Name: "setup shard", SetupOnly: true}}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: contracts.CIOKJob, Status: "in_progress"}}
	r.step(t)
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels["setup shard"] != 1 || s.Verdict != "" ||
		s.SHA != "sha" || len(d.calls) != 2 || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("a setup failure did not run the group again: pushes=%+v staging=%+v; %s", d.calls, s, r.logs.String())
	}
}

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
		{Name: contracts.CIOKJob, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: "slow test", Status: "completed", Conclusion: "timed_out"},
		{Name: "cancelled sibling", Status: "completed", Conclusion: "cancelled"},
	}
	r.step(t)
	requirePushRunUnknownSplit(t, r)
}
