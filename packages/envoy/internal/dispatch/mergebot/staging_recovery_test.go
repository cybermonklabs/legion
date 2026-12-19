package mergebot_test

import (
	"fmt"
	"reflect"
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
		{Name: mergebot.StagingCIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: mergebot.StagingPrivateNamesCheck, Status: "completed", Conclusion: "success"},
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
	rows, err := r.p.Query(t.Context(), `select number,head,reason,run,test from merge_bot_staging_left order by number`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var left []mergebot.StagingLeft
	for rows.Next() {
		var row mergebot.StagingLeft
		if err := rows.Scan(&row.Number, &row.Head, &row.Reason, &row.Run, &row.Test); err != nil {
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
	r.g.jobs[100] = cancelledStagingJobs() // Another required job is still in progress.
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

// An outside cancel of one job while the gates conclude leaves ci-ok (staging) failed, so the run
// is red rather than incomplete. Its restart must not wait for the window to judge the current
// input: readiness is read again when the restarted run ends, and the 15-minute bound holds even
// when the window does not judge (a held token mint, for example).
func TestMergeBotRecoveryRestartsBeforeTheWindowJudgesTheInput(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	r.step(t)
	before := r.first(t)
	if len(before.Pushes) != 1 || before.Pushes[0].Run != 100 || before.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the first run was not bound and completed: %+v", before)
	}
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: mergebot.StagingCIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: mergebot.StagingPrivateNamesCheck, Status: "completed", Conclusion: "success"},
		{Name: "test-x86_64 (2)", Status: "completed", Conclusion: "cancelled"},
	}
	// The window has not judged the current input: no judgement, as after a restart whose first
	// pass has not run.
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
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.StagingCIOKCheck, Status: "completed", Conclusion: "success"},
		{Name: mergebot.StagingPrivateNamesCheck, Status: "completed", Conclusion: "success"},
		{Name: "test-arm64 (1)", Status: "completed", Conclusion: "cancelled"}}
	r.step(t)
	s := r.first(t)
	if s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels["test-arm64 (1)"] != 1 {
		t.Fatalf("incomplete required work did not remain pending on a new push: %+v", s)
	}
}

func cancelRecoveryThreeTimes(t *testing.T, r *stagingRig, jobs []mergebot.RunJob) mergebot.Staging {
	t.Helper()
	holdRecoveryPushes(r)
	r.step(t)
	for _, run := range []int64{100, 200, 300} {
		r.g.jobs[run] = jobs
		// A fresh process must use persisted counts, not a process-local counter.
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
		{Name: "z producer", Status: "completed", Conclusion: "cancelled"},
		{Name: "a consumer", Status: "completed", Conclusion: "failure", Steps: 2, FailedSteps: 1},
		{Name: mergebot.StagingCIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
	}
	s := cancelRecoveryThreeTimes(t, r, jobs)
	left := recoveryLeft(t, r)
	if s.Verdict != mergebot.StagingCancelledThrice || len(left) != 4 {
		t.Fatalf("third cancellation has no departures: staging=%+v left=%+v", s, left)
	}
	for _, row := range left {
		if row.Reason != mergebot.LeftCancelledThrice || row.Run != 300 || row.Test != "a consumer, z producer" {
			t.Fatalf("departure has the wrong cause: %+v", row)
		}
	}
}

func TestMergeBotRecoveryAdmitsNoRunOutsideItsRef(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"scratch/x", "main", "gh-readonly-queue/main/pr-1-parent", "automation/merge-bot/" + uuid.Must(uuid.NewV7()).String() + "/1"} {
		t.Run(branch, func(t *testing.T) {
			r := newStagingRig(t)
			r.g.noRuns = true
			r.step(t)
			s := r.first(t)
			r.g.noRuns = false
			r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 900, Attempt: 1, Completed: true}, Branch: branch}}
			r.g.jobs[900] = cancelledStagingJobs()
			r.step(t)
			if got := r.first(t); len(got.Pushes) != 1 || got.Pushes[0].Run != 0 || len(got.Cancels) != 0 || got.Verdict != "" {
				t.Fatalf("foreign run was admitted: %+v", got)
			}
			// The same listing surface must be able to bind this staging's own run.
			r.g.runs[0].Branch = s.Pushes[0].Ref
			r.g.jobs[900] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			if got := r.first(t); got.Pushes[0].Run != 900 {
				t.Fatalf("own-ref control was not admitted: %+v", got)
			}
		})
	}
}

func TestMergeBotRecoveryAdmitsTheTwoLevelRefOfEachPush(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	r.g.noRuns = false
	for _, suffix := range []string{"", "/0", "/01", "/-1", "/1/extra", "/1\n", "/99999999999999999999999999999999999", "/2", "/3"} {
		r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 900, Attempt: 1}, Branch: "automation/merge-bot/" + s.ID.String() + suffix}}
		r.step(t)
		if got := r.first(t); got.Pushes[0].Run != 0 || len(got.Pushes) != 1 {
			t.Fatalf("malformed or unsent ref %q was admitted: %+v", suffix, got)
		}
	}
	r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1}, Branch: s.Pushes[0].Ref}}
	r.step(t)
	if got := r.first(t); got.Pushes[0].Run != 100 {
		t.Fatalf("push 1 was not admitted: %+v", got)
	}
	r.g.jobs[100] = cancelledStagingJobs()
	r.g.runs = nil
	r.step(t)
	s = r.first(t)
	if len(s.Pushes) != 2 || s.Pushes[1].Run != 200 {
		t.Fatalf("push 2's two-level ref was not admitted: %+v", s)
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
		{Name: mergebot.StagingCIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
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
		s.Cancels["test-x86_64 (2)"] != 3 || s.Cancels["test-arm64 (1)"] != 3 || s.Cancels[mergebot.StagingCIOKCheck] != 0 {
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
	r.b.Now = func() time.Time { t.Fatal("recovery read the pod clock"); return time.Time{} }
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
	r.step(t) // Push 1 is sent and bound to run 100.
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
	mergebot.StagingStepForTest(t.Context(), pod(), stagingRepo) // B completes its whole step.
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
