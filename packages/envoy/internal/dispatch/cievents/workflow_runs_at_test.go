package cievents

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const ciWorkflowPath = ".github/workflows/ci.yaml"

func storedRunsAt(t *testing.T, pool *store.Pool, sha string) StoredRuns {
	t.Helper()
	stored, err := WorkflowRunsAt(t.Context(), pool, "Octo-Org/Octo-Repo", sha, ciWorkflowPath, "pull_request")
	if err != nil {
		t.Fatalf("WorkflowRunsAt at %s: %v", sha, err)
	}
	return stored
}

func attemptLines(attempts []StoredAttempt) []string {
	lines := make([]string, len(attempts))
	for i, a := range attempts {
		started := "nil"
		if a.RunStartedAt != nil {
			started = a.RunStartedAt.UTC().Format(time.RFC3339)
		}
		lines[i] = fmt.Sprintf("%d/%d branch=%s status=%s conclusion=%s started=%s updated=%s", a.RunID, a.Attempt,
			a.HeadBranch, a.Status, a.Conclusion, started, a.UpdatedAt.UTC().Format(time.RFC3339))
	}
	return lines
}

func running(a testAttempt) testAttempt {
	a.status, a.conclusion = "in_progress", nil
	return a
}

func deliveredNow(t *testing.T, a testAttempt, seq uint64) Message {
	t.Helper()
	msg := a.delivery(t, seq)
	msg.PublishedAt = time.Now().UTC()
	return msg
}

func laneServing(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update ci_lane_controls set serving = true, backfill_completed_at = now()
		where generation = (select max(generation) from ci_lane_controls)`); err != nil {
		t.Fatal(err)
	}
}

// WorkflowRunsAt answers every attempt the record holds of the workflow's runs that the event
// started at the head, in (run, attempt) order, and reads them whole where nothing says the record
// may lack a run or a newer state of one. Runs of another workflow or event at the head are left
// out. A running attempt at an open pull request's head, which the repair lists as an open run to
// read (need 9) but which the record does not lack, reads whole. Mutants: the path or event filter
// left out (the other rows join the answer); the repository compared without lower() (no rows:
// no_run); the 30-minute evidence read from the run alone (the job's delivery ignored:
// stale_unfinished); every repair need counted (need 9: repair_owed).
func TestWorkflowRunsAtAnswersTheHeadsAttemptsWhole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, pool *store.Pool, seq *sequence, sha string)
		want []string
	}{
		{"completed attempts beside another workflow's and another event's runs", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			lint := newTestAttempt(9403, 1, 8403, sha, stamp(10))
			lint.path = ".github/workflows/lint.yaml"
			group := newTestAttempt(9402, 1, 8402, sha, stamp(10))
			group.event, group.branch = "merge_group", "gh-readonly-queue/main/pr-1"
			two := newTestAttempt(9401, 2, 8411, sha, stamp(100))
			two.conclusion = "failure"
			applyEach(t, pool, newTestAttempt(9401, 1, 8401, sha, stamp(10)).delivery(t, seq.take()), two.delivery(t, seq.take()),
				lint.delivery(t, seq.take()), group.delivery(t, seq.take()))
		}, []string{
			"9401/1 branch=feature status=completed conclusion=success started=2026-12-19T02:00:10Z updated=2026-12-19T02:01:10Z",
			"9401/2 branch=feature status=completed conclusion=failure started=2026-12-19T02:01:40Z updated=2026-12-19T02:02:40Z",
		}},
		{"a running attempt delivered within 30 minutes", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, newTestAttempt(9401, 1, 8401, sha, stamp(10)).delivery(t, seq.take()),
				deliveredNow(t, running(newTestAttempt(9401, 2, 8411, sha, stamp(100))), seq.take()))
		}, []string{
			"9401/1 branch=feature status=completed conclusion=success started=2026-12-19T02:00:10Z updated=2026-12-19T02:01:10Z",
			"9401/2 branch=feature status=in_progress conclusion= started=2026-12-19T02:01:40Z updated=2026-12-19T02:02:40Z",
		}},
		{"a running attempt at an open pull request's head", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			(&world{t: t, pool: pool}).openHead(testRepo, 1, sha)
			applyEach(t, pool, deliveredNow(t, running(newTestAttempt(9401, 1, 8401, sha, stamp(10))), seq.take()))
		}, []string{
			"9401/1 branch=feature status=in_progress conclusion= started=2026-12-19T02:00:10Z updated=2026-12-19T02:01:10Z",
		}},
		{"a running attempt whose job was delivered within 30 minutes", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, running(newTestAttempt(9401, 1, 8401, sha, stamp(10))).delivery(t, seq.take()))
			if _, err := pool.Exec(t.Context(), `insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status,
				first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (84011, $1, $2, 9401, 1, 'in_progress', now(), now(), now(), now(), 99, $3, 'job')`, testRepo, sha, testEpoch); err != nil {
				t.Fatal(err)
			}
		}, []string{
			"9401/1 branch=feature status=in_progress conclusion= started=2026-12-19T02:00:10Z updated=2026-12-19T02:01:10Z",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, _ := testPool(t)
			laneServing(t, pool)
			var seq sequence
			sha := strings.Repeat("4", 40)
			tc.seed(t, pool, &seq, sha)
			stored := storedRunsAt(t, pool, sha)
			if !stored.Whole || stored.Why != "" {
				t.Errorf("WorkflowRunsAt reads whole %t (%q), want whole", stored.Whole, stored.Why)
			}
			if got := attemptLines(stored.Attempts); !slices.Equal(got, tc.want) {
				t.Errorf("WorkflowRunsAt answers\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

// A run keeps its newest 100 attempts, so one that holds exactly 100 reads whole from its oldest
// held attempt. Mutant: attempts required from 1 whatever the count (attempt_missing; fails).
func TestWorkflowRunsAtReadsTheNewest100AttemptsWhole(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	laneServing(t, pool)
	var seq sequence
	sha := strings.Repeat("6", 40)
	for n := 1; n <= 101; n++ {
		applyEach(t, pool, newTestAttempt(9406, n, 8406, sha, stamp(10*n)).delivery(t, seq.take()))
	}
	stored := storedRunsAt(t, pool, sha)
	if !stored.Whole || len(stored.Attempts) != 100 || stored.Attempts[0].Attempt != 2 || stored.Attempts[99].Attempt != 101 {
		t.Errorf("WorkflowRunsAt over 100 held attempts reads whole %t (%q), %d attempts; want whole, 2 through 101",
			stored.Whole, stored.Why, len(stored.Attempts))
	}
}

// WorkflowRunsAt is not whole, with the first reason in this order, where the record may lack a run
// of the head or a newer state of one: the lane's gap, the lane not serving, the head held before
// the activation, no run held, a stub or gone row, a hole in a run's attempts, a newest attempt not
// started after the activation, an attempt with no status or no update time, a completed attempt
// with no conclusion, an earlier attempt not completed, an uncovered workflow_run receipt, a job of
// an attempt the record lacks, a workflow-run repair at the head that gave up or is owed, and a
// running newest attempt with no evidence newer than 30 minutes. A case of a later rule seeds a
// serving lane. Mutants: each rule left out (that case reads whole; fails).
func TestWorkflowRunsAtIsNotWholeWhereTheRecordMayLackARun(t *testing.T) {
	t.Parallel()
	exec := func(t *testing.T, pool *store.Pool, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	one := func(sha string) testAttempt { return newTestAttempt(9401, 1, 8401, sha, stamp(10)) }
	for _, tc := range []struct {
		name   string
		active bool
		seed   func(t *testing.T, pool *store.Pool, seq *sequence, sha string)
		why    string
	}{
		{"no activation of the lane", false, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
		}, GapLaneNotActive},
		{"the lane suspended", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			exec(t, pool, `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
				values (2, $1, 'pause', 'test', now(), $2, 1, 'lane-control:2:pause', '{}')`, contracts.LaneSuspend, testEpoch)
		}, GapLaneSuspended},
		{"the lane active and not serving", false, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			activatedLongAgo(t, pool)
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
		}, "lane_not_serving"},
		{"the head held before the activation", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			exec(t, pool, `insert into ci_lane_head_holds (generation, repo, head_sha, held_at, cause_kind, cause_delivery)
				values (1, $1, $2, now(), 'check_run', 'replaced')`, testRepo, sha)
		}, GapHeadBeforeActivation},
		{"no run of the workflow held, another workflow's held", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			lint := one(sha)
			lint.path = ".github/workflows/lint.yaml"
			applyEach(t, pool, lint.delivery(t, seq.take()))
		}, "no_run"},
		{"a stub of a later attempt", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()),
				failedRead(t, contracts.GithubWorkflowRun, 9401, 2, sha, 403, stamp(20), seq.take()))
		}, "stub"},
		{"a stub of a run no attempt of which is held", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()),
				failedRead(t, contracts.GithubWorkflowRun, 9409, 0, sha, 404, stamp(20), seq.take()))
		}, "stub"},
		{"a gone attempt", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()), repairOf(t, contracts.RepairInput{
				Kind: contracts.GithubWorkflowRun, Repo: testRepo, ObjectID: 9401, Attempt: 1, Need: "8", HeadSHA: sha,
				Reason: contracts.RepairOverdue, BoundaryEpoch: testEpoch, ReadAt: stamp(60), Status: 404, Phase: contracts.RepairPhaseObject,
			}, seq.take()))
		}, GapGone},
		{"attempts 1 and 3", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()), newTestAttempt(9401, 3, 8413, sha, stamp(30)).delivery(t, seq.take()))
		}, GapAttemptMissing},
		{"attempt 2 alone", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, newTestAttempt(9401, 2, 8411, sha, stamp(30)).delivery(t, seq.take()))
		}, GapAttemptMissing},
		{"a run started before the activation", false, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			exec(t, pool, `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control,
				serving, backfill_completed_at) values (1, 'activate', 'now', 'test', now(), $1, 0, 'lane-control:1:now', '{}', true, now())`, testEpoch)
		}, GapBeforeActivation},
		{"a newest attempt with no start", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()), newTestAttempt(9401, 2, 8411, sha, time.Time{}).delivery(t, seq.take()))
		}, GapBeforeActivation},
		{"an attempt with no status", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			exec(t, pool, `update ci_workflow_runs set status = '' where run_id = 9401`)
		}, "no_status"},
		{"an attempt with no update time", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			exec(t, pool, `alter table ci_workflow_runs drop constraint ci_workflow_runs_whole`)
			exec(t, pool, `update ci_workflow_runs set updated_at = null where run_id = 9401`)
		}, "no_updated_at"},
		{"a completed attempt with no conclusion", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			exec(t, pool, `update ci_workflow_runs set conclusion = '' where run_id = 9401`)
		}, "no_conclusion"},
		{"an earlier attempt not completed", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, running(one(sha)).delivery(t, seq.take()), newTestAttempt(9401, 2, 8411, sha, stamp(100)).delivery(t, seq.take()))
		}, "attempt_unfinished"},
		{"an uncovered workflow_run receipt", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			exec(t, pool, `insert into ci_receipt_debts
				(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
				values ($1, $2, $3, 'workflow_run', 9401, '', 2, 'missing-attempt', $4, 10, now())`, testRepo, testRepoID, sha, testEpoch)
		}, GapCICopyNotApplied},
		{"a job of an attempt the record lacks", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			exec(t, pool, `insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status,
				first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (84012, $1, $2, 9401, 2, 'queued', now(), now(), now(), now(), 99, $3, 'rerun-job')`, testRepo, sha, testEpoch)
		}, "job_without_run"},
		{"a workflow-run repair that gave up at the head", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			exec(t, pool, `insert into pull_request_heads (repo, number, head_sha, state) values ($1, 1, $2, 'open')`, testRepo, sha)
			exec(t, pool, `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status,
				run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, read_at, read_status,
				read_phase, stream_seq, stream_epoch, delivery)
				values (9490, 1, 8490, $1, $2, '.github/workflows/lint.yaml', 'pull_request', 'in_progress', now() - interval '49 hours',
				now() - interval '48 hours', now() - interval '48 hours', now() - interval '48 hours', now() - interval '48 hours',
				now() - interval '47 hours', now() - interval '47 hours', 200, 'object', 50, $3, 'lint')`, testRepo, sha, testEpoch)
		}, GapRepairGaveUp},
		{"a workflow-run repair owed at the head", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()))
			w := &world{t: t, pool: pool}
			w.openHead(testRepo, 1, sha)
			w.run(runRow{ID: 401, HeadSHA: sha, runState: runState{AppID: testApp, CheckSuiteID: 540, Status: "completed", Conclusion: "success",
				HTMLURL: "https://github.com/" + testRepo + "/actions/runs/9777/job/401"}, FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(0))})
			w.doneSuite(540, sha, 1, 1, mins(10))
		}, "repair_owed"},
		{"a running attempt last delivered over 30 minutes ago", true, func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, one(sha).delivery(t, seq.take()), running(newTestAttempt(9401, 2, 8411, sha, stamp(30))).delivery(t, seq.take()))
			exec(t, pool, `insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status,
				first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (84011, $1, $2, 9401, 1, 'completed', now(), now(), now(), now(), 99, $3, 'job')`, testRepo, sha, testEpoch)
		}, "stale_unfinished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, _ := bareTestPool(t)
			if tc.active {
				activatedLongAgo(t, pool)
				laneServing(t, pool)
			}
			var seq sequence
			sha := strings.Repeat("5", 40)
			tc.seed(t, pool, &seq, sha)
			if stored := storedRunsAt(t, pool, sha); stored.Whole || stored.Why != tc.why {
				t.Errorf("WorkflowRunsAt reads whole %t (%q), want not whole (%q)", stored.Whole, stored.Why, tc.why)
			}
		})
	}
}

// A caller's transaction whose statements each take a snapshot of their own is refused: the runs
// and the receipts read apart could miss a run stored between them.
func TestWorkflowRunsAtRefusesATransactionWithoutOneSnapshot(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if stored, err := WorkflowRunsAt(ctx, tx, testRepo, strings.Repeat("7", 40), ciWorkflowPath, "pull_request"); err == nil {
		t.Errorf("WorkflowRunsAt in a read-committed transaction answered %+v, want an error", stored)
	}
}
