package cievents

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The record's stub rows and workflow jobs, applied by the handlers as the intake applies them
// (plan W2-E4): a repair answer with no body about an object the record lacks leaves a stub of its
// read facts, which a delivery or an answer with a body replaces whole.

// failedRead is a repair answer of kind about object id (attempt for a workflow run) at sha,
// GitHub's status with no body, read at readAt, at seq.
func failedRead(t *testing.T, kind string, id int64, attempt int, sha string, status int, readAt time.Time, seq uint64) Message {
	t.Helper()
	return repairOf(t, contracts.RepairInput{
		Kind: kind, Repo: testRepo, ObjectID: id, Attempt: attempt, Need: "7", HeadSHA: sha, Reason: contracts.RepairOverdue,
		BoundaryEpoch: testEpoch, ReadAt: readAt, Status: status, Phase: contracts.RepairPhaseObject,
	}, seq)
}

// attemptFacts are what the record holds of run's attempt: whether it holds a row, whether that row
// is a stub, whether it is gone, and its read status (0 for none).
type attemptFacts struct {
	held, stub, gone bool
	readStatus       int32
}

func attemptHeld(t *testing.T, pool *store.Pool, run int64, attempt int) attemptFacts {
	t.Helper()
	var f attemptFacts
	err := pool.QueryRow(t.Context(), `select true, stub, gone, coalesce(read_status, 0) from ci_workflow_runs
		where run_id = $1 and run_attempt = $2`, run, attempt).Scan(&f.held, &f.stub, &f.gone, &f.readStatus)
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		t.Fatal(err)
	}
	return f
}

// suiteHeld is attemptFacts for check suite id.
func suiteHeld(t *testing.T, pool *store.Pool, id int64) attemptFacts {
	t.Helper()
	var f attemptFacts
	err := pool.QueryRow(t.Context(), `select true, stub, gone, coalesce(read_status, 0) from ci_check_suites
		where check_suite_id = $1`, id).Scan(&f.held, &f.stub, &f.gone, &f.readStatus)
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		t.Fatal(err)
	}
	return f
}

// jobDeliveryOf is GitHub's workflow_job delivery of job id of run's attempt at sha, in status, at seq.
func jobDeliveryOf(t *testing.T, id, run int64, attempt int, sha, status string, at time.Time, seq uint64) Message {
	t.Helper()
	job := map[string]any{"id": id, "run_id": run, "run_attempt": attempt, "head_sha": sha, "status": status,
		"conclusion": nil, "started_at": githubTime(at), "completed_at": nil}
	if status == "completed" {
		job["conclusion"], job["completed_at"] = "success", githubTime(at.Add(time.Minute))
	}
	return deliveryOf(t, contracts.GithubWorkflowJob, mustJSON(t, map[string]any{
		"action": status, "workflow_job": job, "repository": testRepository("main"),
	}), seq)
}

// A queued check run, a workflow run in progress and a repair answer of a queued suite store whole
// rows under the stub migration's checks: none is a stub and none is refused. Mutant: a check that
// names started_at, completed_at or run_started_at (each store refused; fails).
func TestQueuedAndInProgressObjectsStoreAfterTheStubMigration(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("a", 40)
	queued := delivery(t, recorded(t, "created", testRun{id: 8801, suite: 8800, sha: sha, repo: testRepo}, func(_, checkRun map[string]any) {
		checkRun["status"], checkRun["conclusion"], checkRun["started_at"], checkRun["completed_at"] = "queued", nil, nil, nil
	}), seq.take())
	running := newTestAttempt(8810, 1, 8800, sha, time.Time{})
	running.status, running.conclusion = "in_progress", nil
	suite := newTestSuite(8800, sha, 0, stamp(5))
	suite.status, suite.conclusion = "queued", nil
	applyEach(t, pool, queued, running.delivery(t, seq.take()), suite.answer(t, "2", stamp(6), seq.take()))
	run, ok := stored(t, pool, 8801)
	if !ok || run.Stub || run.Status != "queued" || run.StartedAt != nil {
		t.Errorf("the queued run is %+v (held %t), want a whole row, queued, with no start", run, ok)
	}
	if got := attemptHeld(t, pool, 8810, 1); !got.held || got.stub {
		t.Errorf("the attempt in progress is %+v, want a whole row", got)
	}
	if got := suiteHeld(t, pool, 8800); !got.held || got.stub {
		t.Errorf("the queued suite is %+v, want a whole row", got)
	}
}

// GitHub's 403 to the read of a missing attempt leaves a stub of the attempt with read status 403;
// its 404 then makes the stub gone. The same holds for need 8's read of a workflow run whose attempt
// the read names none of: its stub is at attempt 0. Mutant: an answer with no row dropped (no stub;
// fails).
func TestA403OrA404ForAMissingAttemptIsRecordedOnItsStub(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("b", 40)
	applyEach(t, pool, failedRead(t, contracts.GithubWorkflowRun, 8900, 2, sha, 403, stamp(10), seq.take()))
	if got := attemptHeld(t, pool, 8900, 2); !got.stub || got.readStatus != 403 || got.gone {
		t.Errorf("after the 403 attempt 2 is %+v, want a stub with read status 403", got)
	}
	applyEach(t, pool, failedRead(t, contracts.GithubWorkflowRun, 8900, 2, sha, 404, stamp(20), seq.take()))
	if got := attemptHeld(t, pool, 8900, 2); !got.stub || got.readStatus != 404 || !got.gone {
		t.Errorf("after the 404 attempt 2 is %+v, want a gone stub", got)
	}
	applyEach(t, pool, failedRead(t, contracts.GithubWorkflowRun, 8901, 0, sha, 404, stamp(30), seq.take()))
	if got := attemptHeld(t, pool, 8901, 0); !got.stub || !got.gone {
		t.Errorf("after need 8's 404 run 8901 holds %+v at attempt 0, want a gone stub", got)
	}
}

// A delivery of a workflow run's attempt deletes the run's attempt-0 stub, which need 8's read left,
// so the suite reads as holding its workflow run: keeping the run's newest attempts deletes every
// attempt below them. Mutant: that delete left out (the stub kept; fails).
func TestStoringAnAttemptDeletesTheRunsAttemptZeroStub(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("c", 40)
	applyEach(t, pool, failedRead(t, contracts.GithubWorkflowRun, 9000, 0, sha, 404, stamp(10), seq.take()))
	if got := attemptHeld(t, pool, 9000, 0); !got.gone {
		t.Fatalf("need 8's 404 left %+v at attempt 0, want a gone stub", got)
	}
	applyEach(t, pool, newTestAttempt(9000, 1, 9090, sha, stamp(1)).delivery(t, seq.take()))
	if got := attemptHeld(t, pool, 9000, 0); got.held {
		t.Errorf("after attempt 1's delivery run 9000 still holds %+v at attempt 0, want no stub", got)
	}
	if got := attemptHeld(t, pool, 9000, 1); !got.held || got.stub {
		t.Errorf("attempt 1 is %+v, want a whole row", got)
	}
}

// A delivery of a later attempt keeps a lower attempt's stub, need 7's read of a missing attempt:
// the run holds fewer than maxAttempts attempts, so none is below the newest it keeps, and attempt
// 1 is not read again. Mutant: every attempt below the lowest stored one deleted (the stub gone;
// fails).
func TestStoringAnAttemptKeepsALowerAttemptsStub(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("e", 40)
	applyEach(t, pool, failedRead(t, contracts.GithubWorkflowRun, 9300, 1, sha, 404, stamp(10), seq.take()))
	if got := attemptHeld(t, pool, 9300, 1); !got.stub || !got.gone {
		t.Fatalf("need 7's 404 left %+v at attempt 1, want a gone stub", got)
	}
	applyEach(t, pool, newTestAttempt(9300, 2, 9390, sha, stamp(1)).delivery(t, seq.take()))
	if got := attemptHeld(t, pool, 9300, 1); !got.held || !got.stub || !got.gone {
		t.Errorf("after attempt 2's delivery run 9300 holds %+v at attempt 1, want its gone stub kept", got)
	}
}

// A suite GitHub answers 404 to is gone, and its names read the gone gap; a check_suite delivery of
// it then clears gone, and the gap with it. A run answered 404 and then answered 200 by the backfill
// is the same. Mutant: gone kept on a delivery (the names stay gapped; fails).
func TestADeliveryOrA200AnswerClearsGone(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("d", 40)
	applyEach(t, pool, runDelivery(t, 9101, 9100, sha, "lint", stamp(1), stamp(2), seq.take()),
		failedRead(t, contracts.GithubCheckSuite, 9100, 0, sha, 404, stamp(10), seq.take()))
	if gaps := gapsOf(readHead(t, pool, testRepo, sha), GapGone); len(gaps) != 1 || gaps[0].SuiteID != 9100 || !suiteHeld(t, pool, 9100).gone {
		t.Fatalf("after the suite's 404 the head reads gone gaps %+v, want suite 9100's", gaps)
	}
	applyEach(t, pool, newTestSuite(9100, sha, 1, stamp(20)).delivery(t, seq.take()))
	if got := suiteHeld(t, pool, 9100); got.gone || got.stub {
		t.Errorf("after the suite's delivery it is %+v, want a whole row, not gone", got)
	}
	if gaps := gapsOf(readHead(t, pool, testRepo, sha), GapGone); len(gaps) != 0 {
		t.Errorf("after the suite's delivery the head reads gone gaps %+v, want none", gaps)
	}

	run := newTestRun(9201)
	run.sha = sha
	applyEach(t, pool, failedRead(t, contracts.GithubCheckRun, run.id, 0, sha, 404, stamp(30), seq.take()))
	if got, _ := stored(t, pool, run.id); !got.Gone {
		t.Fatalf("after the run's 404 it is %+v, want gone", got)
	}
	body := recorded(t, "completed", run, nil)
	applyEach(t, pool, repairOf(t, contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: testRepo, ObjectID: run.id, HeadSHA: sha,
		Reason: contracts.RepairColdStart, BoundaryEpoch: testEpoch, ReadAt: stamp(40), Status: 200, Phase: contracts.RepairPhaseObject,
		Body: restAnswer(t, body)}, seq.take()))
	if got, _ := stored(t, pool, run.id); got.Gone || got.Stub {
		t.Errorf("after the backfill's 200 answer the run is gone %t, stub %t, want neither", got.Gone, got.Stub)
	}
}

// A workflow job keeps its row once completed, a day later and after a newer delivery of an older
// status, and the record places its check run in the job's attempt. Mutants: the row deleted on
// completion (no placement; fails); a queued delivery after the completion taking the row back
// (fails).
func TestJobRowsArePermanentAndPlaceRunsInTheirAttempt(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("e", 40)
	applyEach(t, pool,
		jobDeliveryOf(t, 9301, 9310, 2, sha, "queued", stamp(1), seq.take()),
		jobDeliveryOf(t, 9301, 9310, 2, sha, "completed", stamp(2), seq.take()),
		jobDeliveryOf(t, 9301, 9310, 2, sha, "in_progress", stamp(3), seq.take()),
		runDelivery(t, 9301, 9300, sha, "build", stamp(2), stamp(3), seq.take()))
	if _, err := pool.Exec(t.Context(), `update ci_workflow_jobs set first_stored_at = first_stored_at - interval '1 day'`); err != nil {
		t.Fatal(err)
	}
	var status string
	var attempt int32
	if err := pool.QueryRow(t.Context(), `select status, run_attempt from ci_workflow_jobs where job_id = 9301`).Scan(&status, &attempt); err != nil {
		t.Fatalf("read job 9301: %v", err)
	}
	if status != "completed" || attempt != 2 {
		t.Errorf("job 9301 holds %s at attempt %d, want completed at attempt 2", status, attempt)
	}
	if placed := readHead(t, pool, testRepo, sha).Placed[9301]; placed != 2 {
		t.Errorf("the record places run 9301 in attempt %d, want 2", placed)
	}
}

// A run answer too large to keep is recorded as a read, its state as it was. Mutant: a too-large
// answer dropped (no read recorded; the run read every pass; fails).
func TestATooLargeAnswerIsRecordedAsARead(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("f", 40)
	run := testRun{id: 9401, suite: 9400, sha: sha, repo: testRepo}
	applyEach(t, pool, delivery(t, recorded(t, "created", run, func(_, checkRun map[string]any) {
		checkRun["status"], checkRun["conclusion"], checkRun["started_at"], checkRun["completed_at"] = "in_progress", nil, githubTime(stamp(1)), nil
	}), seq.take()))
	applyEach(t, pool, repairOf(t, contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: testRepo, ObjectID: 9401, HeadSHA: sha,
		Need: "1", Reason: contracts.RepairOverdue, BoundaryEpoch: testEpoch, ReadAt: stamp(30), Status: 200, TooLarge: true,
		Phase: contracts.RepairPhaseObject}, seq.take()))
	got, _ := stored(t, pool, 9401)
	if got.Status != "in_progress" || !sameTime(got.ReadAt, stamp(30)) || deref(got.ReadStatus) != int32(200) {
		t.Errorf("after a too-large answer run 9401 is %s, read %s with %v, want in progress, read at %s with 200",
			got.Status, timeText(got.ReadAt), deref(got.ReadStatus), stamp(30).Format(time.RFC3339))
	}
}
