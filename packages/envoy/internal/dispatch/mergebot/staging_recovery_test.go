package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func cancelledStagingJobs() []mergebot.RunJob {
	return []mergebot.RunJob{
		{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: "test-x86_64 (2)", Status: "completed", Conclusion: "cancelled"},
		{Name: "test-arm64 (1)", Status: "in_progress"},
	}
}

func holdRecoveryPushes(r *stagingRig) {
	for _, run := range []int64{100, 200, 300, 400} {
		r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	}
}

func recoveryLeft(t *testing.T, r *stagingRig) []mergebot.StagingLeft {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select number,head,reason,run,test,named_pull_requests from merge_bot_staging_left order by number`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var left []mergebot.StagingLeft
	for rows.Next() {
		var row mergebot.StagingLeft
		if err := rows.Scan(&row.Number, &row.Head, &row.Reason, &row.Run, &row.Test, &row.Named); err != nil {
			t.Fatal(err)
		}
		left = append(left, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return left
}

func TestMergeBotRecoveryKeepsEveryPullRequestOnAnOutsideCancel(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	r.step(t)
	before := r.first(t)
	r.g.jobs[100] = cancelledStagingJobs()
	r.step(t)
	after := r.first(t)
	if len(after.Pushes) != 2 || after.Pushes[1].Reason != mergebot.PushOutsideCancel ||
		after.SHA != before.SHA || !reflect.DeepEqual(after.Members, before.Members) || after.Verdict != "" {
		t.Fatalf("outside cancel changed the group or did not restart: %+v", after)
	}
	if left := recoveryLeft(t, r); len(left) != 0 {
		t.Fatalf("outside cancel removed members: %+v", left)
	}
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	if len(r.builder.sent) != 2 || r.builder.sent[1].ExpectSHA != before.SHA ||
		!reflect.DeepEqual(r.builder.sent[0].Members, r.builder.sent[1].Members) {
		t.Fatalf("restart pushed another SHA or members: %+v", r.builder.sent)
	}
}

func TestMergeBotRecoveryPushesTheNextRefWithinFifteenMinutes(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	r.step(t)
	r.g.jobs[100] = cancelledStagingJobs()
	var observed time.Time
	r.g.onJobs = func(run int64) {
		if run == 100 && observed.IsZero() {
			if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&observed); err != nil {
				t.Fatal(err)
			}
		}
	}
	r.step(t)
	s := r.first(t)
	if observed.IsZero() || len(s.Pushes) != 2 {
		t.Fatalf("cancel was not restarted in its first poll: observed=%v staging=%+v", observed, s)
	}
	push := s.Pushes[1]
	if push.IntendedAt.Before(observed) || push.SentAt.Before(push.IntendedAt) ||
		push.SentAt.Sub(observed) >= 15*time.Minute || push.Ref != fmt.Sprintf("automation/merge-bot/%s/2", s.ID) {
		t.Fatalf("restart was not intended and sent in the observing step: %+v", push)
	}
	if mergebot.StagingRunGrace+mergebot.StagingInterval >= 15*time.Minute {
		t.Fatal("a missing run cannot be restarted within fifteen minutes")
	}
}

func TestMergeBotRecoveryRestartsBeforeTheWindowJudgesTheInput(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	r.step(t)
	before := r.first(t)
	if len(before.Pushes) != 1 || before.Pushes[0].Run != 100 {
		t.Fatalf("the first run was not bound: %+v", before)
	}
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: "test-x86_64 (2)", Status: "completed", Conclusion: "cancelled"},
	}
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, mergewindow.Snapshot{}, mergewindow.Evaluation{})
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	after := r.first(t)
	if len(after.Pushes) != 2 || after.Pushes[1].Reason != mergebot.PushOutsideCancel || after.Cancels["test-x86_64 (2)"] != 1 ||
		after.SHA != before.SHA || !reflect.DeepEqual(after.Members, before.Members) || after.Verdict != "" {
		t.Fatalf("an outside cancel waited for the window's judgement: %+v; %s", after, r.logs.String())
	}
	if left := recoveryLeft(t, r); len(left) != 0 {
		t.Fatalf("outside cancel removed members: %+v", left)
	}
}

func TestMergeBotRecoveryAnIncompleteRequiredJobIsNoPass(t *testing.T) {
	t.Parallel()
	// ci-ok, the listed check, fails on a job that it needs and that was cancelled: the cancel
	// explains the failure, so the staging tests the same commit again (spec R3).
	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
			{Name: "private-names", Status: "completed", Conclusion: "success"},
			{Name: "test-arm64 (1)", Status: "completed", Conclusion: "cancelled"}}
		r.step(t)
		s := r.first(t)
		if s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels["test-arm64 (1)"] != 1 || len(s.Cancels) != 1 {
			t.Fatalf("incomplete required work did not remain pending on a new push: %+v", s)
		}
	})
	// A listed check that still runs is no pass, even when GitHub lists its run as a success and
	// each other job passed; the run passes once that check passes (spec R21).
	t.Run("in_progress", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.d.ended = map[int64]string{100: "success"}
		r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"},
			{Name: "private-names", Status: "completed", Conclusion: "success"},
			{Name: "test-arm64 (1)", Status: "completed", Conclusion: "success"}}
		r.step(t)
		if s := r.first(t); s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
			t.Fatalf("a run with a listed check that still runs was judged: %+v", s)
		}
		r.g.jobs[100][0].Status, r.g.jobs[100][0].Conclusion = "completed", "success"
		r.step(t)
		if s := r.first(t); s.Verdict != mergebot.StagingPassed {
			t.Fatalf("the run did not pass once its last job passed: %+v", s)
		}
	})
}

// A cancelled job that ci-ok needs is no pass even when its run reports success: ci-ok fails on it,
// and the job's own conclusion, not the run's, restarts the staging.
func TestMergeBotRecoveryACancelledRequiredJobIsNoPassInASuccessfulRun(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	r.d.ended = map[int64]string{100: "success"}
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: "test-arm64 (1)", Status: "completed", Conclusion: "cancelled"}}
	r.step(t)
	s := r.first(t)
	if s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels["test-arm64 (1)"] != 1 || len(s.Cancels) != 1 {
		t.Fatalf("a cancelled job in a successful run did not restart on a new push: %+v", s)
	}
}

// unreadableRunJobs is GitHub refusing the job list of one run, as for a workflow that never started.
type unreadableRunJobs struct {
	mergebot.StagingReads
	run int64
}

func (g unreadableRunJobs) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	if run == g.run {
		return nil, errors.New("the jobs of a run that never started are unreadable")
	}
	return g.StagingReads.RunJobs(ctx, repo, run)
}

// forgetfulRunListing is GitHub's run listing failing once it has shown run's end.
type forgetfulRunListing struct {
	mergebot.StagingReads
	run  int64
	seen bool
}

func (g *forgetfulRunListing) EventRuns(ctx context.Context, repo, sha, event, ref string) ([]mergebot.StagingRun, error) {
	if g.seen {
		return nil, errors.New("the run listing is unavailable")
	}
	runs, err := g.StagingReads.EventRuns(ctx, repo, sha, event, ref)
	g.seen = slices.ContainsFunc(runs, func(r mergebot.StagingRun) bool { return r.ID == g.run && r.Completed })
	return runs, err
}

func runCauses(t *testing.T, r *stagingRig) int {
	t.Helper()
	var causes int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_run_causes where repo=$1`, stagingRepo).Scan(&causes); err != nil {
		t.Fatal(err)
	}
	return causes
}

// A GitHub run that ends cancelled, stale or startup_failure is not a result (spec R5). The bot
// keeps every member and tests the same commit again at once, under the next ref, at most twice;
// the third such end, whatever names it, ends the group with that end's cause and blames no member.
func TestMergeBotRecoveryNotAResult(t *testing.T) {
	t.Parallel()
	// end makes GitHub end run with conclusion. A cancelled run ended before its ci-ok, the listed
	// check, ran, so the checks decide nothing (spec R21); each job that ran passed, or, when second,
	// one of them was cancelled. A stale run holds a test that failed in its groups step and a job
	// that timed out, which makes only a cancelled run a result; unless second, it also holds a job
	// that failed in setup, and GitHub refuses the run's failure evidence. A run that never started
	// has no job, GitHub refuses to list its jobs, and its run listing fails once it has shown the
	// end. The caller sets the bot up before end, which gives it the refusals.
	end := func(r *stagingRig, run int64, conclusion string, second bool) {
		if r.d.ended == nil {
			r.d.ended = map[int64]string{}
		}
		r.d.ended[run] = conclusion
		switch conclusion {
		case "cancelled":
			jobs := []mergebot.RunJob{{Name: "private-names", Status: "completed", Conclusion: "success"},
				{Name: "test-arm64 (1)", Status: "completed", Conclusion: "success"}}
			if second {
				jobs[1].Conclusion = "cancelled"
			}
			r.g.jobs[run] = jobs
		case "stale":
			r.g.jobs[run] = append(pushRedJobs(), mergebot.RunJob{Name: "slow test", HeadSHA: "sha", Status: "completed", Conclusion: "timed_out"})
			if !second {
				r.g.jobs[run] = append(r.g.jobs[run], mergebot.RunJob{Name: "setup shard", HeadSHA: "sha", Status: "completed",
					Conclusion: "failure", Steps: 2, FailedSteps: 1, FailedInSetupStep: true})
				r.b.StagingGitHub = unreadablePushRunFailures{r.g}
			}
		case "startup_failure":
			r.g.jobs[run] = []mergebot.RunJob{}
			r.b.StagingGitHub = &forgetfulRunListing{StagingReads: unreadableRunJobs{StagingReads: r.g, run: run}, run: run}
		}
	}
	once := func(t *testing.T, conclusion string) (*stagingRig, mergebot.Staging) {
		t.Helper()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		end(r, 100, conclusion, false)
		r.step(t)
		return r, r.first(t)
	}
	// thrice ends three runs of one staging, each in another way and each read by a new bot: a
	// cancel that names its job, a stale run with a failed test, a timeout and readable evidence,
	// and a run that never started.
	thrice := func(t *testing.T) (*stagingRig, mergebot.Staging) {
		t.Helper()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.step(t)
		for i, conclusion := range []string{"cancelled", "stale", "startup_failure"} {
			restartStagingBot(r)
			end(r, int64(i+1)*100, conclusion, true)
			r.step(t)
		}
		return r, r.first(t)
	}
	for _, conclusion := range []string{"cancelled", "stale", "startup_failure"} {
		t.Run(conclusion, func(t *testing.T) {
			t.Parallel()
			r, s := once(t, conclusion)
			if s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels["workflow ("+conclusion+")"] != 1 || len(s.Members) != 4 {
				t.Fatalf("a %s run was read as a result: %+v", conclusion, s)
			}
			if left := recoveryLeft(t, r); len(left) != 0 || runCauses(t, r) != 0 {
				t.Fatalf("a %s run removed members or recorded a cause: %+v", conclusion, left)
			}
		})
	}
	t.Run("tested_again_at_once", func(t *testing.T) {
		t.Parallel()
		r, s := once(t, "stale")
		if len(s.Pushes) != 2 || s.Pushes[1].SentAt.IsZero() || s.Pushes[1].Ref != fmt.Sprintf("automation/merge-bot/%s/2", s.ID) {
			t.Fatalf("the step that read the stale run sent no next push: %+v", s.Pushes)
		}
		r.builder.mu.Lock()
		defer r.builder.mu.Unlock()
		if len(r.builder.sent) != 2 || r.builder.sent[1].ExpectSHA != s.SHA || !reflect.DeepEqual(r.builder.sent[0].Members, r.builder.sent[1].Members) {
			t.Fatalf("the next push tested another commit or other members: %+v", r.builder.sent)
		}
	})
	t.Run("third_end_ends_group", func(t *testing.T) {
		t.Parallel()
		r, s := thrice(t)
		if s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 ||
			s.Cancels["test-arm64 (1)"] != 1 || s.Cancels["workflow (stale)"] != 1 || s.Cancels["workflow (startup_failure)"] != 1 {
			t.Fatalf("the third run with no result did not end the group: %+v", s)
		}
		r.builder.mu.Lock()
		defer r.builder.mu.Unlock()
		if len(r.builder.sent) != 3 {
			t.Fatalf("sent %d pushes; want three and no fourth run of the commit", len(r.builder.sent))
		}
	})
	t.Run("no_member_blamed", func(t *testing.T) {
		t.Parallel()
		r, s := thrice(t)
		left := recoveryLeft(t, r)
		if len(left) != len(s.Members) || len(s.Halves) != 0 || runCauses(t, r) != 0 {
			t.Fatalf("the group's end did not release each member alike: staging=%+v left=%+v", s, left)
		}
		for _, row := range left {
			if row.Reason != mergebot.LeftCancelledThrice || row.Run != 300 || row.Test != "workflow (startup_failure)" {
				t.Fatalf("a member was blamed for a run with no result, or lost the third end's cause: %+v", row)
			}
		}
	})
}

// The recovery is the first record of a run's end with no result: a stop before its write leaves
// the push with no completion, so no verdict budget starts, and the next step that sees the end
// tests the commit again. The end is seen at the run's first sight, or after the bot bound it
// while it ran.
func TestMergeBotRecoveryAStopBeforeTheRecoveryStoresNoEnd(t *testing.T) {
	t.Parallel()
	for _, bound := range []bool{false, true} {
		t.Run(map[bool]string{false: "first_sight", true: "bound"}[bound], func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			if bound {
				r.step(t)
				if s := r.first(t); len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() {
					t.Fatalf("the bot did not bind the run while it ran: %+v", s)
				}
			}
			r.d.ended = map[int64]string{100: "startup_failure"}
			r.g.jobs[100] = []mergebot.RunJob{}
			stop := &stagingStop{at: "before_observe_cancels"}
			r.b.Stagings = &stoppingStagingStore{StagingStore: r.s, stop: stop}
			r.step(t)
			if s := r.first(t); !stop.hit || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() || len(s.Cancels) != 0 {
				t.Fatalf("a stop before the recovery's write stored the run's end: hit=%t %+v", stop.hit, s)
			}
			r.step(t)
			if s := r.first(t); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels["workflow (startup_failure)"] != 1 {
				t.Fatalf("the next step did not test the commit again: %+v", s)
			}
		})
	}
}

func cancelRecoveryThreeTimes(t *testing.T, r *stagingRig, jobs []mergebot.RunJob) mergebot.Staging {
	t.Helper()
	holdRecoveryPushes(r)
	r.step(t)
	for _, run := range []int64{100, 200, 300} {
		r.g.jobs[run] = jobs
		r.b = &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingGitHub: r.g, Builder: r.builder,
			Tokens: r.tokens, Teller: r.b.Teller, Log: r.b.Log}
		r.step(t)
	}
	return r.first(t)
}

func TestMergeBotRecoveryStopsAtTheThirdCancel(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	s := cancelRecoveryThreeTimes(t, r, cancelledStagingJobs())
	if s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 || s.Cancels["test-x86_64 (2)"] != 3 {
		t.Fatalf("third cancel did not stop the staging: %+v", s)
	}
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	if len(r.builder.sent) != 3 {
		t.Fatalf("sent %d pushes; want three and no ref /4", len(r.builder.sent))
	}
	for _, push := range r.builder.sent {
		if strings.HasSuffix(push.Ref, "/4") {
			t.Fatalf("fourth push: %+v", push)
		}
	}
}

func TestMergeBotRecoveryTheThirdCancelNamesItsCause(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	jobs := []mergebot.RunJob{
		{Name: "z producer of PR #42", Status: "completed", Conclusion: "cancelled"},
		{Name: "a consumer", Status: "completed", Conclusion: "failure", Steps: 2, FailedSteps: 1},
		{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
	}
	s := cancelRecoveryThreeTimes(t, r, jobs)
	left := recoveryLeft(t, r)
	if s.Verdict != mergebot.StagingCancelledThrice || len(left) != 4 {
		t.Fatalf("third cancellation has no departures: staging=%+v left=%+v", s, left)
	}
	for _, row := range left {
		if row.Reason != mergebot.LeftCancelledThrice || row.Run != 300 || row.Test != "a consumer, z producer of PR #42" || row.Named != nil {
			t.Fatalf("departure has the wrong cause: %+v", row)
		}
	}
}

func TestMergeBotRecoveryAJobNamedLikeAFixedCauseKeepsItsNamesUnknown(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"start", "workflow"} {
		t.Run(name, func(t *testing.T) {
			r := newStagingRig(t)
			s := cancelRecoveryThreeTimes(t, r, []mergebot.RunJob{{Name: name, Status: "completed", Conclusion: "cancelled"}})
			left := recoveryLeft(t, r)
			if s.Verdict != mergebot.StagingCancelledThrice || s.Cancels[name] != 3 || len(left) != 4 {
				t.Fatalf("the third cancel of the job did not stop the staging: staging=%+v left=%+v", s, left)
			}
			for _, row := range left {
				if row.Reason != mergebot.LeftCancelledThrice || row.Run != 300 || row.Test != name {
					t.Fatalf("departure has the wrong cause: %+v", row)
				}
			}
			requireDeparturesName(t, r, map[int][]int{1: nil, 2: nil, 3: nil, 4: nil})
		})
	}
}

// stillRunningChecks is the default list at the staging commit with ci-ok still running. Listed
// checks that all passed at the staging commit pass it with no run bound (spec R21), so the cases
// that read whether a run outside the push's ref is bound keep a listed check running.
func stillRunningChecks() []mergebot.StagingCheck {
	checks := passingChecks()
	checks[0] = check(checks[0].ID, checks[0].Name, checks[0].App, "")
	return checks
}

func TestMergeBotRecoveryAdmitsNoRunOutsideItsRef(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, branch string }{
		{"a scratch branch", "scratch/x"},
		{"main", "main"},
		{"a merge queue branch", "gh-readonly-queue/main/pr-1-parent"},
		{"another staging's own ref", "automation/merge-bot/" + uuid.Must(uuid.NewV7()).String() + "/1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "success"}, Branch: row.branch}}
			r.atStagingCommit(stillRunningChecks(), verdictStatus)
			r.step(t)
			s := r.first(t)
			if len(s.Pushes) != 1 || s.Pushes[0].Run != 0 || !s.Pushes[0].CompletedAt.IsZero() || len(s.Cancels) != 0 || s.Verdict != "" {
				t.Fatalf("a run listed outside its ref was bound or completed the push: %+v", s)
			}
			r.g.runs[0].Branch = s.Pushes[0].Ref
			r.atStagingCommit(passingChecks(), verdictStatus)
			for range 3 {
				if r.first(t).Verdict != "" {
					break
				}
				r.step(t)
			}
			if got := r.first(t); got.Verdict != mergebot.StagingPassed || got.Pushes[0].Run != 100 {
				t.Fatalf("own-ref control did not pass: %+v", got)
			}
		})
	}
}

func TestMergeBotRecoveryAdmitsNoRunOnItsOwnNumberUnderTheBuildServicePrefix(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	own := r.first(t).Pushes[0].Ref
	build, found := strings.CutPrefix(own, "automation/merge-bot/")
	if !found {
		t.Fatalf("the GitHub tester's first push is %q, not under automation/merge-bot/", own)
	}
	r.g.noRuns = false
	r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "success"},
		Branch: "automation/merge-bot-build/" + build}}
	r.atStagingCommit(stillRunningChecks(), verdictStatus)
	r.step(t)
	if s := r.first(t); len(s.Pushes) != 1 || s.Pushes[0].Run != 0 || !s.Pushes[0].CompletedAt.IsZero() || len(s.Cancels) != 0 || s.Verdict != "" {
		t.Fatalf("a run on %s was bound or completed the push to %s: %+v", r.g.runs[0].Branch, own, s)
	}
	r.g.runs[0].Branch = own
	r.atStagingCommit(passingChecks(), verdictStatus)
	for range 3 {
		if r.first(t).Verdict != "" {
			break
		}
		r.step(t)
	}
	if got := r.first(t); got.Verdict != mergebot.StagingPassed || got.Pushes[0].Run != 100 {
		t.Fatalf("own-ref control did not pass: %+v", got)
	}
}

func TestMergeBotRecoveryAFailFastCancelOfUnrelatedFailureCountsThrice(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	r.step(t)
	jobs := []mergebot.RunJob{
		{Name: "test-x86_64 (2)", Status: "completed", Conclusion: "failure", Steps: 4, FailedSteps: 1},
		{Name: "test-arm64 (1)", Status: "completed", Conclusion: "cancelled"},
		{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
	}
	for n, run := range []int64{100, 200, 300} {
		r.g.jobs[run] = jobs
		r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: run, Attempt: 2, Completed: true, Conclusion: "failure"}, Branch: fmt.Sprintf("automation/merge-bot/%s/%d", r.first(t).ID, n+1)}}
		r.b = &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingGitHub: r.g, Builder: r.builder,
			Tokens: r.tokens, Teller: r.b.Teller, Log: r.b.Log}
		r.step(t)
	}
	s := r.first(t)
	if s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 ||
		s.Cancels["test-x86_64 (2)"] != 3 || s.Cancels["test-arm64 (1)"] != 3 || s.Cancels[mergebot.CIOKCheck] != 0 {
		t.Fatalf("fail-fast failure or rerun reset cancellation counts: %+v", s)
	}
}

func TestMergeBotRecoveryALostRunnerIsAnOutsideCancel(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		jobID int64
		name  string
		steps int
	}{
		{143030674554, "dispatch-browser / shard (3)", 24},
		{140956701409, "daemon-go / daemon-go-race (leg 4)", 0},
	} {
		t.Run(fmt.Sprint(row.jobID), func(t *testing.T) {
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			r.g.jobs[100] = []mergebot.RunJob{{Name: row.name, Status: "completed", Conclusion: "failure", Steps: row.steps, FailedSteps: 0}}
			r.step(t)
			if got := r.first(t); len(got.Pushes) != 2 || got.Cancels[row.name] != 1 || got.Verdict != "" {
				t.Fatalf("lost runner job %d was not recovered: %+v", row.jobID, got)
			}
		})
	}
}

func TestMergeBotRecoveryNoRunWithinTheGraceIsAStartCancel(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.freezeReadinessClock()
	r.step(t)
	if s := r.first(t); len(s.Cancels) != 0 || len(s.Pushes) != 1 {
		t.Fatalf("start was cancelled before the database grace: %+v", s)
	}
	for n := 1; n <= 3; n++ {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where n=$1`, n); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		s := r.first(t)
		if s.Cancels["start"] != n || len(s.Pushes) != min(n+1, 3) {
			t.Fatalf("missing run did not count exactly once: %+v", s)
		}
	}
	if got := r.first(t); got.Verdict != mergebot.StagingCancelledThrice {
		t.Fatalf("third missing run did not stop: %+v", got)
	}
	leftRows := recoveryLeft(t, r)
	if len(leftRows) != 4 {
		t.Fatalf("third missing run has %d departures; want four", len(leftRows))
	}
	for _, left := range leftRows {
		if left.Run != 0 || left.Test != "start" || left.Reason != mergebot.LeftCancelledThrice {
			t.Fatalf("missing run has no start cause: %+v", left)
		}
	}
	requireDeparturesName(t, r, map[int][]int{1: {}, 2: {}, 3: {}, 4: {}})
}

func TestMergeBotRecoveryAnExplainedFailureUsesTheCauseRules(t *testing.T) {
	t.Parallel()
	for _, reaches := range []bool{true, false} {
		t.Run(fmt.Sprint(reaches), func(t *testing.T) {
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			jobs := redStagingJobs()
			jobs = append(jobs, mergebot.RunJob{Name: "sibling", Status: "completed", Conclusion: "cancelled"})
			r.g.jobs[100] = jobs
			file := stagingFile(t, "staging-failed-targets.json")
			if !reaches {
				file = []byte(strings.ReplaceAll(string(file), "pkg/x.go", "unrelated/x.go"))
			}
			r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(file), Cancelled: true}
			r.step(t)
			s := r.first(t)
			if reaches {
				if s.Verdict != mergebot.StagingLeaves || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
					t.Fatalf("explained failure was recovered instead of attributed: %+v", s)
				}
				left := recoveryLeft(t, r)
				if len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure {
					t.Fatalf("explained failure blamed the wrong member: %+v", left)
				}
			} else if len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushRunsAgain || s.Cancels["sibling"] != 1 {
				t.Fatalf("unrelated explained failure did not count cancelled work: %+v", s)
			}
		})
	}
}

func TestMergeBotStagingTwoOverlappingPodsCountEachCancelOnce(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "test-x86_64 (2)", Status: "in_progress"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: "test-x86_64 (2)", Status: "in_progress"}}
	r.step(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "test-x86_64 (2)", Status: "completed", Conclusion: "cancelled"}}

	entered, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	r.g.onJobs = func(run int64) {
		held := false
		first.Do(func() { held = true; close(entered) })
		if held {
			<-release
		}
	}
	pod := func() *mergebot.Bot {
		return &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingGitHub: r.g,
			Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller}
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		mergebot.StagingStepForTest(t.Context(), pod(), stagingRepo)
	}()
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("pod A never reached RunJobs")
	}
	mergebot.StagingStepForTest(t.Context(), pod(), stagingRepo)
	close(release)
	select {
	case <-finished:
	case <-t.Context().Done():
		t.Fatal("pod A did not resume")
	}
	s := r.first(t)
	if s.Cancels["test-x86_64 (2)"] != 1 || len(s.Pushes) != 2 ||
		s.Pushes[1].N != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("overlapping cancellation changed state twice: %+v", s)
	}
	var rows int
	if err := r.p.QueryRow(t.Context(),
		`select count(*) from merge_bot_staging_cancels where staging=$1 and work=$2`,
		s.ID, "test-x86_64 (2)").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("cancel rows = %d; want 1", rows)
	}
}
