package delivery

// The edges of the owed reads (reads_owed.go) and of the scans' tallies (scanRecoveries) that a
// replay, a late event, an earlier attempt, a database away and a scan that failed reach. Every
// case reads only the intake's and the reconcile's effects: its rows, its acknowledgements and its
// log lines.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// edgeRun is what edgeRunGitHub's GitHub answers of deploy run 78 of acme/widgets when asked: a 500
// while failing, and otherwise its attempt, none where attempt is 0 (on the run and on its job),
// completed and successful or still in progress.
type edgeRun struct {
	mu        sync.Mutex
	attempt   int
	completed bool
	failing   bool
}

// answer sets what GitHub answers of the run from now on.
func (r *edgeRun) answer(attempt int, completed, failing bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempt, r.completed, r.failing = attempt, completed, failing
}

// edgeRunGitHub is a GitHub answering run 78 and its one production job as run holds them when
// asked, and a reconcile pass nothing new (answerGitHub).
func edgeRunGitHub(t *testing.T, run *edgeRun) *fakeGitHub {
	fake := newFakeGitHub(t)
	const started, finished = "2024-01-01T07:00:00Z", "2024-01-01T08:00:00Z"
	read := func() (int, bool, bool) {
		run.mu.Lock()
		defer run.mu.Unlock()
		return run.attempt, run.completed, run.failing
	}
	fake.handle("GET /repos/acme/widgets/actions/runs/78", func(w http.ResponseWriter, _ *http.Request) {
		attempt, completed, failing := read()
		if failing {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		answer := map[string]any{
			"id": 78, "run_attempt": attempt, "head_sha": fmt.Sprintf("%040x", 78), "status": "in_progress", "conclusion": nil,
			"html_url": "https://github.com/acme/widgets/actions/runs/78", "head_branch": "main", "event": "push",
			"created_at": started, "run_started_at": started, "updated_at": finished,
			"head_commit": map[string]any{"id": fmt.Sprintf("%040x", 78), "message": "chore: a commit", "timestamp": started},
		}
		if completed {
			answer["status"], answer["conclusion"] = "completed", "success"
		}
		if attempt == 0 {
			answer["run_attempt"] = nil
		}
		mustEncode(t, w, answer)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/78/jobs", func(w http.ResponseWriter, _ *http.Request) {
		attempt, _, _ := read()
		job := map[string]any{
			"name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success", "run_attempt": attempt,
			"started_at": started, "completed_at": finished,
		}
		if attempt == 0 {
			job["run_attempt"] = nil
		}
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []any{job}})
	})
	answerGitHub(t, fake, nil)
	return fake
}

// edgeRunEnvelope is the envelope of run 78 of the deploy workflow at path for action, naming
// attempt.
func edgeRunEnvelope(path, action string, attempt int) map[string]string {
	return map[string]string{"kind": "workflow", "action": action, "repo": "acme/widgets", "path": path, "run_id": "78", "run_attempt": fmt.Sprint(attempt)}
}

// TestAListingSpanningARerunRecordsNoDeployFromThePreviousAttemptsJob: run 78 is stored running at
// attempt 2, and its `completed` delivery is read while GitHub re-runs it between the pages of the
// jobs listing: page 1 holds attempt 1's production job, which succeeded, and page 2 an attempt 2
// job. The read stays owed, since the listing names another attempt than the run. No deploy of run
// 78 may come from it: the only production job the listing showed is attempt 1's, and GitHub
// reports attempt 2 failed.
// Negative control: a jobs write that stores attempt 1's production job beside the run's attempt
// 2, read by a deploy query that does not compare the two, records a deploy of attempt 2.
func TestAListingSpanningARerunRecordsNoDeployFromThePreviousAttemptsJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const started, finished = "2024-01-01T07:00:00Z", "2024-01-01T08:00:00Z"
	var completed atomic.Bool
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/78", func(w http.ResponseWriter, _ *http.Request) {
		answer := map[string]any{
			"id": 78, "run_attempt": 2, "head_sha": fmt.Sprintf("%040x", 78), "status": "in_progress", "conclusion": nil,
			"html_url": "https://github.com/acme/widgets/actions/runs/78", "head_branch": "main", "event": "push",
			"created_at": started, "run_started_at": started, "updated_at": finished,
			"head_commit": map[string]any{"id": fmt.Sprintf("%040x", 78), "message": "chore: a commit", "timestamp": started},
		}
		if completed.Load() {
			answer["status"], answer["conclusion"] = "completed", "failure"
		}
		mustEncode(t, w, answer)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/78/jobs", func(w http.ResponseWriter, r *http.Request) {
		job := func(name string, attempt int) map[string]any {
			return map[string]any{"name": name, "status": "completed", "conclusion": "success", "run_attempt": attempt,
				"started_at": started, "completed_at": finished}
		}
		jobs := []any{}
		switch r.URL.Query().Get("page") {
		case "", "1":
			jobs = append(jobs, job("widgets-release / widgets-release", 1))
		case "2":
			jobs = append(jobs, job("build", 2))
		}
		mustEncode(t, w, map[string]any{"total_count": 2, "jobs": jobs})
	})
	answerGitHub(t, fake, nil)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	base := pathBaseForTest(settings.DeployWorkflowPath)

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", base, "in_progress"), "delivery-running",
		edgeRunEnvelope(settings.DeployWorkflowPath, "in_progress", 2))
	awaitAcknowledged(t, natsClient)
	completed.Store(true)
	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", base, "completed"), "delivery-completed",
		edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`); got != 1 {
		t.Fatalf("control: the listing spanning the re-run left %d owed completions of attempt 2, want 1", got)
	}

	if _, err := RecordProductionDeploys(ctx, pool, settings); err != nil {
		t.Fatal(err)
	}
	if got := count(t, ctx, pool, `select count(*) from deploys where run_id = 78`); got != 0 {
		t.Errorf("%d deploys of run 78 recorded from a listing whose only production job is attempt 1's, while GitHub reports attempt 2 failed; want none", got)
	}
}

const (
	edgeOwedRuns      = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 78`
	edgeOwedCompleted = edgeOwedRuns + ` and completed`
	edgeCompletedRuns = `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and completed_at is not null`
	edgeRunningRuns   = `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and completed_at is null`
	edgeReleaseJobs   = `select count(*) from delivery_run_jobs where repo = 'acme/widgets' and run_id = 78 and conclusion = 'success'`
)

// TestAReplayOfACompletedRunsDeliveryStoresTheCompletionGitHubReportedLate: a `completed` delivery
// of run 78 is read while GitHub still reports the run in progress, so the read stays owed and the
// running run is stored. The same delivery comes again, as a hand-back or the redelivery sweep
// brings it, once GitHub reports the run completed: its read stores the completion and the
// production job, and ends the owed read, with no reconcile pass between.
// Negative control: a read that stores the running answer as the delivery's run effect has the
// replay skip that write, and run 78 keeps no completion.
func TestAReplayOfACompletedRunsDeliveryStoresTheCompletionGitHubReportedLate(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeRun{}
	run.answer(1, false, false)
	fake := edgeRunGitHub(t, run)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	topic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")
	completed := edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1)

	publishDelivery(t, natsClient, topic, "delivery-completed", completed)
	awaitAcknowledged(t, natsClient)
	if running, owed := count(t, ctx, pool, edgeRunningRuns), count(t, ctx, pool, edgeOwedCompleted); running != 1 || owed != 1 {
		t.Fatalf("control: a completed delivery GitHub answered in progress left %d running rows and %d owed completions of run 78, want 1 and 1", running, owed)
	}

	run.answer(1, true, false)
	publishDelivery(t, natsClient, topic, "delivery-completed", completed)
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeCompletedRuns); got != 1 {
		t.Errorf("a replay of delivery-completed once GitHub reported run 78 completed left %d completed rows of it, want 1: the in-progress answer was stored as the delivery's run effect, and the replay skipped the completion", got)
	}
	if got := count(t, ctx, pool, edgeReleaseJobs); got != 1 {
		t.Errorf("run 78 has %d successful production jobs after the replay, want 1", got)
	}
	if got := count(t, ctx, pool, edgeOwedRuns); got != 0 {
		t.Errorf("run 78's read is owed %d times after the replay stored its completion, want none", got)
	}
}

// TestAnOwedRunCompletionOutlivesALateRunningEventAndAnEarlierAttempt: a `completed` delivery of
// attempt 2 of run 78 is read while GitHub still reports attempt 2 in progress, so its completion
// is owed. An `in_progress` delivery of the same attempt handled after it, as GitHub's unordered
// deliveries and the redelivery sweep bring one, while GitHub still reports the run in progress,
// leaves that completion owed. A reconcile pass whose read GitHub answers with attempt 1 completed
// leaves it owed too, and stores nothing of attempt 1 over attempt 2. A later `completed` delivery
// read once GitHub reports attempt 2 completed stores it and ends the owed read.
// Negative control: a read that judges only its own envelope's report deletes the owed completion
// at the `in_progress` delivery.
func TestAnOwedRunCompletionOutlivesALateRunningEventAndAnEarlierAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeRun{}
	run.answer(2, false, false)
	fake := edgeRunGitHub(t, run)
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
	base := pathBaseForTest(settings.DeployWorkflowPath)

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", base, "completed"), "delivery-completed",
		edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeOwedCompleted); got != 1 {
		t.Fatalf("control: a completed delivery GitHub answered in progress left %d owed completions of run 78, want 1", got)
	}

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", base, "in_progress"), "delivery-in-progress",
		edgeRunEnvelope(settings.DeployWorkflowPath, "in_progress", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeOwedCompleted); got != 1 {
		t.Fatalf("an in_progress delivery handled after the completed one left %d owed completions of run 78, want 1: its read, finished for its own report, ended an obligation it never checked", got)
	}

	run.answer(1, true, false)
	pass()
	if got := count(t, ctx, pool, edgeOwedCompleted); got != 1 {
		t.Fatalf("a repair read GitHub answered with attempt 1 completed left %d owed completions of attempt 2, want 1: an earlier attempt met a later one's obligation", got)
	}
	if got := count(t, ctx, pool, `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and run_attempt = 2 and completed_at is null`); got != 1 {
		t.Fatalf("run 78 holds %d rows of attempt 2 still running after a read answered attempt 1, want 1: the earlier attempt was stored over the later one", got)
	}

	run.answer(2, true, false)
	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", base, "completed"), "delivery-completed-again",
		edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and run_attempt = 2 and completed_at is not null`); got != 1 {
		t.Errorf("run 78 holds %d completed rows of attempt 2 once GitHub reported it, want 1", got)
	}
	if got := count(t, ctx, pool, edgeOwedRuns); got != 0 {
		t.Errorf("run 78's read is owed %d times once attempt 2's completion was stored, want none", got)
	}
}

// TestAnAnswerNamingNoAttemptLeavesTheOwedCompletionOwed: a `completed` delivery of attempt 2 of
// run 78 is read while GitHub reports attempt 2 still running, so run 78 is stored as attempt 2
// running and the completion is owed. GitHub then answers run 78 completed with no attempt named,
// to a second `completed` delivery of attempt 2 and then to the reconcile's repair. That answer
// cannot be ordered against the stored attempt, so the run's write leaves attempt 2 running
// (UpsertRun), and the completion is stored nowhere: it stays owed after both reads, the repair's
// counted on the row. Once GitHub reports attempt 2 completed, a replay of the second delivery
// stores the completion and ends the owe, since the answer the row refused recorded no effect for
// that delivery.
// Negative controls: a read that settles on GitHub's answer alone deletes the owed completion while
// run 78 still holds attempt 2 running; a refused write that records its delivery's effect has the
// replay skip the write, and the completion stays owed.
func TestAnAnswerNamingNoAttemptLeavesTheOwedCompletionOwed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeRun{}
	run.answer(2, false, false)
	fake := edgeRunGitHub(t, run)
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
	topic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")
	const (
		attemptTwoRunning   = `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and run_attempt = 2 and completed_at is null`
		attemptTwoCompleted = `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and run_attempt = 2 and completed_at is not null`
		attemptTwoOwed      = edgeOwedCompleted + ` and run_attempt = 2`
	)

	publishDelivery(t, natsClient, topic, "delivery-running", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if running, owed := count(t, ctx, pool, attemptTwoRunning), count(t, ctx, pool, attemptTwoOwed); running != 1 || owed != 1 {
		t.Fatalf("control: a completed delivery of attempt 2 GitHub answered running left %d rows of attempt 2 running and %d owed completions of it, want 1 and 1", running, owed)
	}

	run.answer(0, true, false)
	publishDelivery(t, natsClient, topic, "delivery-completed", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, attemptTwoRunning); got != 1 {
		t.Fatalf("control: run 78 holds %d rows of attempt 2 running after GitHub answered it completed with no attempt, want 1: that answer was stored over the attempt it cannot be ordered against", got)
	}
	if got := count(t, ctx, pool, attemptTwoOwed); got != 1 {
		t.Fatalf("attempt 2's completion is owed %d times after a delivery's read GitHub answered completed with no attempt, want 1: the read settled while run 78 still holds attempt 2 running", got)
	}
	pass()
	if got := count(t, ctx, pool, attemptTwoOwed+` and reason = 'behind' and reads = 1`); got != 1 {
		t.Fatalf("attempt 2's completion is owed as behind after one repair read %d times, want 1: the repair GitHub answered completed with no attempt either settled the owe or never read it", got)
	}

	run.answer(2, true, false)
	publishDelivery(t, natsClient, topic, "delivery-completed", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if completed, owed := count(t, ctx, pool, attemptTwoCompleted), count(t, ctx, pool, edgeOwedRuns); completed != 1 || owed != 0 {
		t.Errorf("a replay of delivery-completed once GitHub reported attempt 2 completed left %d completed rows of attempt 2 and %d owed reads of run 78, want 1 and 0: the answer the row refused recorded the delivery's run effect, and the replay skipped the write", completed, owed)
	}
}

// TestALateRepairAnswerOfAnEarlierAttemptLeavesTheLaterAttemptStored: a `completed` delivery of
// attempt 1 of run 78 is owed after GitHub fails its read, and the reconcile's repair reads it.
// GitHub's answer to that read, attempt 1 completed, arrives only after a `completed` delivery of
// attempt 2 was read while GitHub reported attempt 2 still running: that read stored attempt 2 and
// owed its completion. The late answer to the older read must not move the stored run back an
// attempt, as no read stores an earlier attempt over a later one (readDeliveryRun). Run 78 still
// holds attempt 2 once the repair's pass ends, and attempt 2's completion stays owed.
// Negative control: a read whose attempt check reads only the obligation it took before it read
// GitHub stores attempt 1 over the attempt 2 the newer read stored.
func TestALateRepairAnswerOfAnEarlierAttemptLeavesTheLaterAttemptStored(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const started, finished = "2024-01-01T07:00:00Z", "2024-01-01T08:00:00Z"
	type runAnswer struct {
		attempt   int
		completed bool
		failing   bool
	}
	var mu sync.Mutex
	current := runAnswer{attempt: 1, completed: true, failing: true}
	holdNext := false
	held, release := make(chan struct{}), make(chan struct{})
	fake := newFakeGitHub(t)
	// Registered after the fake's own close, so it runs first: a held read never keeps the close waiting.
	releaseHeld := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHeld)
	fake.handle("GET /repos/acme/widgets/actions/runs/78", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hold, answer := holdNext, current
		holdNext = false
		mu.Unlock()
		if hold {
			// GitHub's answer as the read was made, before attempt 2 started; it reaches the
			// reader once attempt 2's delivery has been handled.
			answer = runAnswer{attempt: 1, completed: true}
			close(held)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		if answer.failing {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		body := map[string]any{
			"id": 78, "run_attempt": answer.attempt, "head_sha": fmt.Sprintf("%040x", 78), "status": "in_progress", "conclusion": nil,
			"html_url": "https://github.com/acme/widgets/actions/runs/78", "head_branch": "main", "event": "push",
			"created_at": started, "run_started_at": started, "updated_at": finished,
			"head_commit": map[string]any{"id": fmt.Sprintf("%040x", 78), "message": "chore: a commit", "timestamp": started},
		}
		if answer.completed {
			body["status"], body["conclusion"] = "completed", "success"
		}
		mustEncode(t, w, body)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/78/jobs", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []any{map[string]any{
			"name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success", "run_attempt": 1,
			"started_at": started, "completed_at": finished,
		}}})
	})
	answerGitHub(t, fake, nil)
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
	completed := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")
	const attemptTwoStored = `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and run_attempt = 2`

	publishDelivery(t, natsClient, completed, "delivery-attempt-1", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeOwedCompleted); got != 1 {
		t.Fatalf("control: attempt 1's failed read left %d owed completions of run 78, want 1", got)
	}

	mu.Lock()
	holdNext = true
	mu.Unlock()
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		pass()
	}()
	select {
	case <-held:
	case <-passed:
		t.Fatal("control: the repair's pass ended without reading run 78")
	}
	mu.Lock()
	current = runAnswer{attempt: 2}
	mu.Unlock()
	publishDelivery(t, natsClient, completed, "delivery-attempt-2", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, attemptTwoStored); got != 1 {
		releaseHeld()
		<-passed
		t.Fatalf("control: attempt 2's delivery, read while GitHub reported it running, stored %d rows of attempt 2, want 1", got)
	}
	releaseHeld()
	<-passed

	if got := count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`); got != 1 {
		t.Errorf("control: attempt 2's completion is owed %d times after the late answer, want 1", got)
	}
	if got := count(t, ctx, pool, attemptTwoStored); got != 1 {
		var stored int
		if err := pool.QueryRow(ctx, `select run_attempt from delivery_runs where repo = 'acme/widgets' and run_id = 78`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		t.Errorf("run 78 holds attempt %d once the repair's late answer for attempt 1 landed, want the attempt 2 a newer read stored: the late answer to the older read moved the run back an attempt", stored)
	}
}

// TestALateAnswerOfAMergeLeavesTheNewerReadsRowStored: a `closed` delivery of merged pull request
// #42 is owed after GitHub fails its read. Two reads of #42 then overlap. The first, held, takes
// GitHub's answer while #42 is labelled `task`, outside the population; #42 is relabelled
// `non-task`, and the second reads it, stores its complete row and ends the owe. The held answer
// then lands, and its read writes nothing, since the newer read, which took a later ticket before
// it asked GitHub, has written the row (takeMergeRead): #42 keeps the newer read's row. Where the
// late read is the reconcile's repair, the `labeled` delivery's read ended the owe before it, and
// nothing stays owed. Where it is the `labeled` delivery's read, the row as stored disagrees with
// its answer, so it stays owed (mergeStoredAs), and the next repair, which reads #42 non-task, ends
// it.
// Negative controls: a read that writes whatever the order of the reads deletes the row the newer
// read stored; a late read that finishes whatever the row holds leaves nothing owed after the
// `labeled` delivery's late answer.
func TestALateAnswerOfAMergeLeavesTheNewerReadsRowStored(t *testing.T) {
	t.Parallel()
	for _, late := range []string{"repair", "intake"} {
		t.Run("the "+late+"'s answer late", func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			var mu sync.Mutex
			failing, label, holdNext := true, "task", false
			held, release := make(chan struct{}), make(chan struct{})
			var answered atomic.Bool
			fake := newFakeGitHub(t)
			// Registered after the fake's own close, so it runs first: a held read never keeps the close waiting.
			releaseHeld := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseHeld)
			fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				fail, labelled, hold := failing, label, holdNext
				holdNext = false
				mu.Unlock()
				if hold {
					// GitHub's answer as the read was made; it reaches the reader once the newer read has stored #42.
					close(held)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				if fail {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"message":"Server Error"}`)
					return
				}
				mustEncode(t, w, map[string]any{
					"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
					"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": labelled}},
					"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
					"merge_commit_sha": fmt.Sprintf("%040x", 4242), "additions": 10, "deletions": 2, "body": "",
					"head": map[string]any{"ref": "topic/widget"},
				})
				if hold {
					answered.Store(true)
				}
			})
			fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "2" {
					mustEncode(t, w, []any{})
					return
				}
				mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
			})
			answerGitHub(t, fake, nil)
			client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
			awaitBoundDurable(t, natsClient)
			pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
			topic := contracts.GithubResourceSubject("acme", "widgets", "pr", "42")
			envelope := func(action, updated string) map[string]string {
				return map[string]string{
					"kind": "pr", "action": action, "merged": "true", "state": "closed", "repo": "acme/widgets", "number": "42",
					"title": "feat: a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
					"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
					"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
					"updated_at": updated, "merged_at": "2024-01-01T02:00:00Z",
				}
			}
			const (
				owedMerge = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'merge' and number = 42`
				pullRows  = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42 and not partial`
			)

			publishDelivery(t, natsClient, topic, "delivery-merge", envelope("closed", "2024-01-01T02:00:00Z"))
			awaitAcknowledged(t, natsClient)
			if got := count(t, ctx, pool, owedMerge); got != 1 {
				t.Fatalf("control: the merge's failed read left %d owed reads of #42, want 1", got)
			}

			mu.Lock()
			failing, holdNext = false, true
			mu.Unlock()
			relabel := func() {
				mu.Lock()
				label = "non-task"
				mu.Unlock()
			}
			var lateEnded func()
			if late == "repair" {
				passed := make(chan struct{})
				go func() {
					defer close(passed)
					pass()
				}()
				select {
				case <-held:
				case <-passed:
					t.Fatal("control: the repair's pass ended without reading #42")
				}
				relabel()
				publishDelivery(t, natsClient, topic, "delivery-label", envelope("labeled", "2024-01-01T02:05:00Z"))
				awaitAcknowledged(t, natsClient)
				lateEnded = func() { <-passed }
			} else {
				publishDelivery(t, natsClient, topic, "delivery-label", envelope("labeled", "2024-01-01T02:05:00Z"))
				testwait.Receive(t, "the label's read of #42", held)
				relabel()
				pass()
				lateEnded = func() { awaitAcknowledged(t, natsClient) }
			}
			if rows, owed := count(t, ctx, pool, pullRows), count(t, ctx, pool, owedMerge); rows != 1 || owed != 0 {
				releaseHeld()
				lateEnded()
				t.Fatalf("control: the newer read, made while GitHub reported #42 non-task, left %d complete rows and %d owed reads of it, want 1 and 0", rows, owed)
			}
			releaseHeld()
			lateEnded()
			if !answered.Load() {
				t.Fatalf("control: GitHub never sent the %s's held answer", late)
			}
			if got := count(t, ctx, pool, pullRows); got != 1 {
				t.Errorf("#42 has %d complete rows once the %s's late answer, #42 labelled task, landed, want the newer read's 1: the late answer deleted it", got, late)
			}
			owed := count(t, ctx, pool, owedMerge)
			if late == "repair" {
				if owed != 0 {
					t.Errorf("#42's read is owed %d times once the repair's late answer landed, want none: the newer read ended the owe before it", owed)
				}
				return
			}
			if owed != 1 {
				t.Fatalf("#42's read is owed %d times once the intake's late answer landed, want 1: the row as stored disagrees with that answer, so its read stays owed for a read with a later ticket", owed)
			}
			pass()
			if rows, owed := count(t, ctx, pool, pullRows), count(t, ctx, pool, owedMerge); rows != 1 || owed != 0 {
				t.Errorf("the repair after the intake's late answer left %d complete rows and %d owed reads of #42, want 1 and 0", rows, owed)
			}
		})
	}
}

// TestALatePartialCompletionLeavesTheNewerReadsRowStored: merged pull request #42 has a partial
// row, as the merged-PR search writes one, and the reconcile's completion of it reads #42 while
// GitHub names it "feat: a widget". That answer reaches the completion only after #42 was renamed
// "feat: a renamed widget" and a `closed` delivery's read stored its complete row under that title.
// The completion's late answer then writes nothing, since the intake's read took a later ticket
// before it asked GitHub and has written the row (takeMergeRead): #42 keeps the newer read's title.
// Negative control: a completion that writes whatever the order of the reads stores the old title
// over the newer read's row, which a complete row's upsert allows.
func TestALatePartialCompletionLeavesTheNewerReadsRowStored(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	var mu sync.Mutex
	title, holdNext := "feat: a widget", false
	held, release := make(chan struct{}), make(chan struct{})
	var answered atomic.Bool
	fake := newFakeGitHub(t)
	// Registered after the fake's own close, so it runs first: a held read never keeps the close waiting.
	releaseHeld := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHeld)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		named, hold := title, holdNext
		holdNext = false
		mu.Unlock()
		if hold {
			// GitHub's answer as the completion read it; it reaches the completion once the intake's
			// read has stored #42.
			close(held)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		mustEncode(t, w, map[string]any{
			"number": 42, "title": named, "html_url": "https://github.com/acme/widgets/pull/42",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			"merge_commit_sha": fmt.Sprintf("%040x", 4242), "additions": 10, "deletions": 2, "body": "",
			"head": map[string]any{"ref": "topic/widget"},
		})
		if hold {
			answered.Store(true)
		}
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
	})
	answerGitHub(t, fake, nil)
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
	merged := time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC)
	created := merged.Add(-2 * time.Hour)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 42, Title: "feat: a widget", URL: "https://github.com/acme/widgets/pull/42",
		Author: "octocat", CreatedAt: &created, MergedAt: &merged, Partial: true,
	}); err != nil {
		t.Fatalf("seed #42's partial row: %v", err)
	}
	const titled = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42 and not partial and title = $1`

	mu.Lock()
	holdNext = true
	mu.Unlock()
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		pass()
	}()
	select {
	case <-held:
	case <-passed:
		t.Fatal("control: the pass ended without its completion reading #42")
	}
	mu.Lock()
	title = "feat: a renamed widget"
	mu.Unlock()
	publishDelivery(t, natsClient, contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), "delivery-merge", map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "state": "closed", "repo": "acme/widgets", "number": "42",
		"title": "feat: a renamed widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": "2024-01-01T02:05:00Z", "merged_at": "2024-01-01T02:00:00Z",
	})
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, titled, "feat: a renamed widget"); got != 1 {
		releaseHeld()
		<-passed
		t.Fatalf("control: the closed delivery's read left %d complete rows of #42 under its new title, want 1", got)
	}
	releaseHeld()
	<-passed

	if !answered.Load() {
		t.Fatal("control: GitHub never sent the completion's held answer")
	}
	if got := count(t, ctx, pool, titled, "feat: a renamed widget"); got != 1 {
		t.Errorf("#42 has %d complete rows under the newer read's title once the completion's late answer landed, want 1: the late answer wrote its old title over it", got)
	}
}

// TestALateAnswerOfAMergeIsOrderedAgainstTheBackfill: merged pull request #42 is stored complete
// with 1 addition and the body trailer ABC-1, an edit marked its inputs stale
// (ForgetAttributionInputs), and a `closed` delivery of it is owed after GitHub fails its read. The
// reconcile's repair reads #42, and GitHub's answer, 10 additions and the body as it stood, reaches
// the repair only after the attribution backfill read #42. Where the body was edited to name ABC-2
// first, the backfill stores ABC-2 and ends the stale mark. The backfill read the inputs alone, so
// the repair's late answer, whose read began before it, writes its 10 additions and keeps the
// backfill's ABC-2 (mergeRead.claim, claimInputs). Where the body names ABC-3 and a second edit
// marks the row stale while the backfill reads its commits, the backfill's updated_at guard voids
// its store, and a store that wrote nothing overtakes no read: the repair's late answer is stored
// whole, its 10 additions and ABC-3. Where GitHub answers the backfill #42 gone, the backfill stores
// the row's own ABC-1 back and ends the stale mark; that store carries no answer of GitHub and takes
// no ticket, so the repair's late answer, the body edited to name ABC-2, is stored. Each way the
// repair finishes, and nothing stays owed.
// Negative controls: a backfill whose store takes no ticket leaves the repair's late answer to
// write ABC-1 over ABC-2, and with the stale mark ended no later pass reads #42 again; a backfill
// whose store orders the whole row leaves the repair's 10 additions unwritten; a voided store that
// keeps its ticket leaves the repair's ABC-3 unwritten; a store-back that claims a ticket leaves the
// repair's ABC-2 unwritten under the stale mark it ended.
func TestALateAnswerOfAMergeIsOrderedAgainstTheBackfill(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"applied", "voided", "gone"} {
		t.Run("the backfill's store "+mode, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			var mu sync.Mutex
			failing, gone, body, holdPull, holdCommits := true, false, "Dispatch: ABC-1", false, false
			heldPull, releasePull := make(chan struct{}), make(chan struct{})
			heldCommits, releaseCommits := make(chan struct{}), make(chan struct{})
			var answered atomic.Bool
			fake := newFakeGitHub(t)
			// Registered after the fake's own close, so they run first: a held read never keeps the close waiting.
			releaseRepair := sync.OnceFunc(func() { close(releasePull) })
			t.Cleanup(releaseRepair)
			releaseBackfill := sync.OnceFunc(func() { close(releaseCommits) })
			t.Cleanup(releaseBackfill)
			hold := func(held, release chan struct{}, r *http.Request) bool {
				close(held)
				select {
				case <-release:
					return true
				case <-r.Context().Done():
					return false
				}
			}
			fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				fail, missing, text, held := failing, gone, body, holdPull
				holdPull = false
				mu.Unlock()
				// GitHub's answer as the repair read it; it reaches the repair once the backfill has
				// stored, or failed to store, #42's inputs.
				if held && !hold(heldPull, releasePull, r) {
					return
				}
				switch {
				case fail:
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"message":"Server Error"}`)
					return
				case missing:
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
					return
				}
				mustEncode(t, w, map[string]any{
					"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
					"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
					"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
					"merge_commit_sha": fmt.Sprintf("%040x", 4242), "additions": 10, "deletions": 2, "body": text,
					"head": map[string]any{"ref": "topic/widget"},
				})
				if held {
					answered.Store(true)
				}
			})
			fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				held := holdCommits
				holdCommits = false
				mu.Unlock()
				// The backfill's read of the commits, held while a second edit marks the row stale.
				if held && !hold(heldCommits, releaseCommits, r) {
					return
				}
				if r.URL.Query().Get("page") == "2" {
					mustEncode(t, w, []any{})
					return
				}
				mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
			})
			answerGitHub(t, fake, nil)
			client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
			awaitBoundDurable(t, natsClient)
			pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
			const (
				owedMerge = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'merge' and number = 42`
				trailered = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42 and not partial and not attribution_inputs_stale and attribution_body_trailer_keys = $1::text[]`
				added     = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42 and not partial and additions = $1`
				bodyKeys  = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42 and not partial and attribution_body_trailer_keys = $1::text[]`
			)

			publishDelivery(t, natsClient, contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), "delivery-merge", map[string]string{
				"kind": "pr", "action": "closed", "merged": "true", "state": "closed", "repo": "acme/widgets", "number": "42",
				"title": "feat: a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
				"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
				"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
				"updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			})
			awaitAcknowledged(t, natsClient)
			if got := count(t, ctx, pool, owedMerge); got != 1 {
				t.Fatalf("control: the merge's failed read left %d owed reads of #42, want 1", got)
			}
			merged := time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC)
			created := merged.Add(-2 * time.Hour)
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: "acme/widgets", Number: 42, Title: "feat: a widget", URL: "https://github.com/acme/widgets/pull/42",
				Author: "octocat", CreatedAt: &created, MergedAt: &merged, MergeCommitSHA: new(fmt.Sprintf("%040x", 4242)),
				Additions: new(1), Attribution: &AttributionInputs{BodyTrailerKeys: []string{"ABC-1"}},
			}); err != nil {
				t.Fatalf("seed #42's complete row: %v", err)
			}
			if err := ForgetAttributionInputs(ctx, pool, "acme/widgets", 42); err != nil {
				t.Fatal(err)
			}

			mu.Lock()
			failing, holdPull = false, true
			switch mode {
			case "voided":
				// The body the repair and the backfill both read, which the voided store does not write.
				body = "Dispatch: ABC-3"
			case "gone":
				// The body as the edit left it, which the repair reads before GitHub answers #42 gone.
				body = "Dispatch: ABC-2"
			}
			mu.Unlock()
			passed := make(chan struct{})
			go func() {
				defer close(passed)
				pass()
			}()
			select {
			case <-heldPull:
			case <-passed:
				t.Fatal("control: the repair's pass ended without reading #42")
			}
			backfill := NewReconcile(pool, client, broker, attributor)
			switch mode {
			case "applied":
				mu.Lock()
				body = "Dispatch: ABC-2"
				mu.Unlock()
				err := backfill.reconcileAttributionInputs(ctx)
				if got := count(t, ctx, pool, trailered, []string{"ABC-2"}); err != nil || got != 1 {
					releaseRepair()
					<-passed
					t.Fatalf("control: the backfill of #42's edited body left %d complete rows naming ABC-2 with the stale mark ended, want 1 (error %v)", got, err)
				}
			case "voided":
				mu.Lock()
				holdCommits = true
				mu.Unlock()
				backfilled := make(chan error, 1)
				go func() { backfilled <- backfill.reconcileAttributionInputs(ctx) }()
				testwait.Receive(t, "the backfill's read of #42's commits", heldCommits)
				if err := ForgetAttributionInputs(ctx, pool, "acme/widgets", 42); err != nil {
					t.Fatal(err)
				}
				releaseBackfill()
				err := testwait.Receive(t, "the backfill's end", backfilled)
				stale := count(t, ctx, pool, bodyKeys+` and attribution_inputs_stale and additions = 1`, []string{"ABC-1"})
				claimed := count(t, ctx, pool, `select count(*) from delivery_merge_reads where repo = 'acme/widgets' and number = 42 and inputs_written > 0`)
				if err != nil || stale != 1 || claimed != 0 {
					releaseRepair()
					<-passed
					t.Fatalf("control: the backfill an edit voided left %d complete rows of #42 with 1 addition, ABC-1 and the stale mark, want 1, and %d claims of its inputs, want none (error %v)", stale, claimed, err)
				}
			case "gone":
				mu.Lock()
				gone = true
				mu.Unlock()
				err := backfill.reconcileAttributionInputs(ctx)
				if got := count(t, ctx, pool, trailered, []string{"ABC-1"}); err != nil || got != 1 {
					releaseRepair()
					<-passed
					t.Fatalf("control: the backfill GitHub answered #42 gone left %d complete rows naming ABC-1 with the stale mark ended, want 1: it did not store the row's own inputs back (error %v)", got, err)
				}
			}
			releaseRepair()
			<-passed

			if !answered.Load() {
				t.Fatal("control: GitHub never sent the repair's held answer")
			}
			switch mode {
			case "applied":
				if got := count(t, ctx, pool, trailered, []string{"ABC-2"}); got != 1 {
					t.Errorf("#42 has %d complete rows naming the edited body's ABC-2 once the repair's late answer landed, want 1: the late answer wrote ABC-1 over the backfill's newer read", got)
				}
				if got := count(t, ctx, pool, added, 10); got != 1 {
					t.Errorf("#42 has %d complete rows with the repair's 10 additions once its late answer landed, want 1: the backfill, which read the inputs alone, overtook the repair's read of every other fact", got)
				}
			case "voided":
				if got, keys := count(t, ctx, pool, added, 10), count(t, ctx, pool, bodyKeys, []string{"ABC-3"}); got != 1 || keys != 1 {
					t.Errorf("#42 has %d complete rows with the repair's 10 additions and %d naming its ABC-3 once its late answer landed, want 1 and 1: the backfill's voided store, which wrote nothing, overtook the repair's read", got, keys)
				}
			case "gone":
				if got := count(t, ctx, pool, trailered, []string{"ABC-2"}); got != 1 {
					t.Errorf("#42 has %d complete rows naming the repair's ABC-2 once its late answer landed, want 1: the backfill's store-back, which carried no answer of GitHub, overtook the repair's read", got)
				}
			}
			if got := count(t, ctx, pool, owedMerge); got != 0 {
				t.Errorf("#42's read is owed %d times once the repair's late answer landed, want none: the row as stored agrees with that answer", got)
			}
		})
	}
}

// edgeJobsRun is what edgeJobsGitHub's GitHub answers of deploy run 78 of acme/widgets: a 500 while
// failing, and otherwise the run at attempt, none where attempt is 0, completed and successful, and
// its jobs as list makes them for the attempt the run was at when the listing was asked for, or a
// 500 while jobsFailing, or a rate limit while jobsLimited. Where hold is set, the next listing is
// held once asked for, closing held, until release is closed; where holdRun is set, the next read
// of the run is, with the run as it stands when released. listings counts the listings asked for.
type edgeJobsRun struct {
	mu          sync.Mutex
	attempt     int
	failing     bool
	jobsFailing bool
	jobsLimited bool
	hold        bool
	holdRun     bool
	listings    int
	list        func(attempt int) (total int, jobs []any)
	held        chan struct{}
	release     chan struct{}
}

// set changes what GitHub answers from now on.
func (r *edgeJobsRun) set(change func(*edgeJobsRun)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change(r)
}

// edgeJobsGitHub is a GitHub answering run 78 and its jobs as run holds them, and a reconcile pass
// nothing new (answerGitHub). A page past the first lists no job, under the same total.
func edgeJobsGitHub(t *testing.T, run *edgeJobsRun) *fakeGitHub {
	fake := newFakeGitHub(t)
	const started, finished = "2024-01-01T07:00:00Z", "2024-01-01T08:00:00Z"
	fake.handle("GET /repos/acme/widgets/actions/runs/78", func(w http.ResponseWriter, r *http.Request) {
		run.mu.Lock()
		holdRun := run.holdRun
		run.holdRun = false
		run.mu.Unlock()
		if holdRun {
			close(run.held)
			select {
			case <-run.release:
			case <-r.Context().Done():
				return
			}
		}
		run.mu.Lock()
		attempt, failing := run.attempt, run.failing
		run.mu.Unlock()
		if failing {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		answer := map[string]any{
			"id": 78, "run_attempt": attempt, "head_sha": fmt.Sprintf("%040x", 78), "status": "completed", "conclusion": "success",
			"html_url": "https://github.com/acme/widgets/actions/runs/78", "head_branch": "main", "event": "push",
			"created_at": started, "run_started_at": started, "updated_at": finished,
			"head_commit": map[string]any{"id": fmt.Sprintf("%040x", 78), "message": "chore: a commit", "timestamp": started},
		}
		if attempt == 0 {
			answer["run_attempt"] = nil
		}
		mustEncode(t, w, answer)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/78/jobs", func(w http.ResponseWriter, r *http.Request) {
		first := r.URL.Query().Get("page") == "" || r.URL.Query().Get("page") == "1"
		run.mu.Lock()
		attempt, hold, list, jobsFailing, jobsLimited := run.attempt, run.hold, run.list, run.jobsFailing, run.jobsLimited
		run.hold = false
		if first {
			run.listings++
		}
		run.mu.Unlock()
		if hold {
			close(run.held)
			select {
			case <-run.release:
			case <-r.Context().Done():
				return
			}
		}
		switch {
		case jobsFailing:
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		case jobsLimited:
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
			return
		}
		total, jobs := list(attempt)
		if !first {
			jobs = []any{}
		}
		mustEncode(t, w, map[string]any{"total_count": total, "jobs": jobs})
	})
	answerGitHub(t, fake, nil)
	return fake
}

// edgeJob is GitHub's answer for a job named name that ran in attempt, none where attempt is 0,
// completed with conclusion, or still running where conclusion is empty.
func edgeJob(name, conclusion string, attempt int) map[string]any {
	job := map[string]any{"name": name, "status": "completed", "conclusion": conclusion, "run_attempt": attempt,
		"started_at": "2024-01-01T07:00:00Z", "completed_at": "2024-01-01T08:00:00Z"}
	if conclusion == "" {
		job["status"], job["conclusion"], job["completed_at"] = "in_progress", nil, nil
	}
	if attempt == 0 {
		job["run_attempt"] = nil
	}
	return job
}

// edgeReleaseJob is run 78's production job.
const edgeReleaseJob = "widgets-release / widgets-release"

// edgeJobAs counts run 78's jobs named $1 that concluded $2.
const edgeJobAs = `select count(*) from delivery_run_jobs where repo = 'acme/widgets' and run_id = 78 and name = $1 and conclusion = $2`

// TestALateJobsListingOfAnEarlierAttemptLeavesTheLaterAttemptsJobs: a `completed` delivery of
// attempt 1 of run 78 is owed after GitHub fails its read. The reconcile's repair reads attempt 1
// completed, and its listing of the run's jobs, attempt 1's production job failed, is held. Attempt
// 2 is then stored, ended, with its production job successful. The held listing lands: it is attempt
// 1's, which the stored run has passed, so it writes nothing (upsertRunJobs), and the read stays owed
// as behind, since the jobs it was owed for are not stored. Once the owe is due, the next repair
// reads attempt 2 and its jobs, and ends it.
// Negative control: a jobs write fenced on nothing stores attempt 1's failed job over attempt 2's.
func TestALateJobsListingOfAnEarlierAttemptLeavesTheLaterAttemptsJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 1, failing: true, held: make(chan struct{}), release: make(chan struct{}),
		list: func(attempt int) (int, []any) {
			conclusion := "success"
			if attempt == 1 {
				conclusion = "failure"
			}
			return 1, []any{edgeJob(edgeReleaseJob, conclusion, attempt)}
		}}
	fake := edgeJobsGitHub(t, run)
	// Registered after the fake's own close, so it runs first: a held listing never keeps the close waiting.
	releaseHeld := sync.OnceFunc(func() { close(run.release) })
	t.Cleanup(releaseHeld)
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"),
		"delivery-completed", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeOwedCompleted); got != 1 {
		t.Fatalf("control: a completed delivery GitHub failed the read of left %d owed completions of run 78, want 1", got)
	}

	run.set(func(r *edgeJobsRun) { r.failing, r.hold = false, true })
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		pass()
	}()
	select {
	case <-run.held:
	case <-passed:
		t.Fatal("control: the repair's pass ended without listing run 78's jobs")
	}
	started := time.Date(2024, 1, 1, 9, 0, 0, 0, time.UTC)
	ended := started.Add(time.Hour)
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: "acme/widgets", RunID: 78, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", 78), HeadCommitAt: started,
		StartedAt: started, CompletedAt: &ended, Conclusion: new(DeliveryRunConclusionSuccess),
		URL: "https://github.com/acme/widgets/actions/runs/78", RunAttempt: new(2),
	}); err != nil {
		releaseHeld()
		<-passed
		t.Fatalf("store attempt 2 of run 78: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 78, []DeliveryRunJob{{
		Repo: "acme/widgets", RunID: 78, Name: edgeReleaseJob, StartedAt: &started, CompletedAt: &ended, Conclusion: new(DeliveryJobConclusionSuccess),
	}}, true); err != nil {
		releaseHeld()
		<-passed
		t.Fatalf("store attempt 2's production job: %v", err)
	}
	releaseHeld()
	<-passed

	if failed, succeeded := count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "failure"), count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success"); failed != 0 || succeeded != 1 {
		t.Fatalf("run 78 holds its production job failed %d times and successful %d times once attempt 1's late listing landed, want 0 and 1: the listing of attempt 1 wrote over attempt 2's jobs", failed, succeeded)
	}
	if got := count(t, ctx, pool, edgeOwedCompleted+` and reason = 'behind'`); got != 1 {
		t.Fatalf("run 78's completion is owed as behind %d times once the repair's jobs listing was refused, want 1: the read ended without storing the jobs it was owed for", got)
	}

	run.set(func(r *edgeJobsRun) { r.attempt = 2 })
	if _, err := pool.Exec(ctx, `update delivery_reads_owed set next_read_at = now() where repo = 'acme/widgets' and subject = 'run' and number = 78`); err != nil {
		t.Fatalf("make run 78's owed read due: %v", err)
	}
	pass()
	if owed, succeeded := count(t, ctx, pool, edgeOwedRuns), count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success"); owed != 0 || succeeded != 1 {
		t.Errorf("the repair that read attempt 2 left %d owed reads of run 78 and %d successful production jobs, want 0 and 1", owed, succeeded)
	}
}

// TestARunReadTheStoredRunPassedListsNoJobs: attempt 2 of run 78 is stored, ended. A `completed`
// delivery of attempt 1 is read while GitHub still answers attempt 1, ended. The answer leaves the
// stored attempt 2 as it is (UpsertRun), whose jobs are no listing of attempt 1's, so the read
// lists no jobs and stays owed as behind; a replay of the delivery once GitHub answers attempt 2
// lists its jobs and ends the owe.
// Negative control: a read that lists the jobs whatever the stored run holds asks GitHub for
// attempt 1's listing, which it cannot store.
func TestARunReadTheStoredRunPassedListsNoJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 1, list: func(attempt int) (int, []any) {
		return 1, []any{edgeJob(edgeReleaseJob, "success", attempt)}
	}}
	fake := edgeJobsGitHub(t, run)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	started := time.Date(2024, 1, 1, 9, 0, 0, 0, time.UTC)
	ended := started.Add(time.Hour)
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: "acme/widgets", RunID: 78, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", 78), HeadCommitAt: started,
		StartedAt: started, CompletedAt: &ended, Conclusion: new(DeliveryRunConclusionSuccess),
		URL: "https://github.com/acme/widgets/actions/runs/78", RunAttempt: new(2),
	}); err != nil {
		t.Fatalf("store attempt 2 of run 78: %v", err)
	}
	topic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")
	envelope := edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1)

	publishDelivery(t, natsClient, topic, "delivery-completed", envelope)
	awaitAcknowledged(t, natsClient)
	run.mu.Lock()
	listings := run.listings
	run.mu.Unlock()
	if owed := count(t, ctx, pool, edgeOwedRuns+` and reason = 'behind'`); listings != 0 || owed != 1 {
		t.Fatalf("a read GitHub answered attempt 1 over a stored attempt 2 listed run 78's jobs %d times and left %d owed reads as behind, want none and 1", listings, owed)
	}

	run.set(func(r *edgeJobsRun) { r.attempt = 2 })
	publishDelivery(t, natsClient, topic, "delivery-completed", envelope)
	awaitAcknowledged(t, natsClient)
	if owed, succeeded := count(t, ctx, pool, edgeOwedRuns), count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success"); owed != 0 || succeeded != 1 {
		t.Errorf("a replay once GitHub answered attempt 2 left %d owed reads of run 78 and %d successful production jobs, want 0 and 1", owed, succeeded)
	}
}

// TestAReplayThatWroteAnEarlierAttemptsJobsStoresTheLaterOnes: delivery A of run 78 stores attempt 1
// ended, with its production job failed. Delivery B of attempt 2 then stores attempt 2 ended, but
// GitHub fails its jobs listing, so attempt 2's completion stays owed. A comes again, as the
// redelivery sweep brings it, once GitHub lists attempt 2's production job successful. A wrote the
// run's jobs before, but its read finishes on the listing it made now, so it stores attempt 2's job
// and ends the owe.
// Negative control: a read whose jobs write skips the effect its delivery applied before ends the
// owe while run 78 holds attempt 1's failed job beside attempt 2.
func TestAReplayThatWroteAnEarlierAttemptsJobsStoresTheLaterOnes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 1, list: func(attempt int) (int, []any) {
		conclusion := "success"
		if attempt == 1 {
			conclusion = "failure"
		}
		return 1, []any{edgeJob(edgeReleaseJob, conclusion, attempt)}
	}}
	fake := edgeJobsGitHub(t, run)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	topic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")

	publishDelivery(t, natsClient, topic, "delivery-a", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)
	if failed, owed := count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "failure"), count(t, ctx, pool, edgeOwedRuns); failed != 1 || owed != 0 {
		t.Fatalf("control: delivery A of attempt 1 left %d failed production jobs and %d owed reads of run 78, want 1 and 0", failed, owed)
	}
	run.set(func(r *edgeJobsRun) { r.attempt, r.jobsFailing = 2, true })
	publishDelivery(t, natsClient, topic, "delivery-b", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`); got != 1 {
		t.Fatalf("control: delivery B of attempt 2, whose jobs GitHub failed, left %d owed completions of attempt 2, want 1", got)
	}

	run.set(func(r *edgeJobsRun) { r.jobsFailing = false })
	publishDelivery(t, natsClient, topic, "delivery-a", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)
	failed, succeeded, owed := count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "failure"), count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success"), count(t, ctx, pool, edgeOwedRuns)
	if failed != 0 || succeeded != 1 || owed != 0 {
		t.Errorf("delivery A again left run 78's production job failed %d times and successful %d times, and %d owed reads, want 0, 1 and 0: the read skipped attempt 2's jobs because A wrote attempt 1's", failed, succeeded, owed)
	}
}

// TestAJobsListingNamingNoAttemptLeavesTheStoredAttemptsJobs: attempt 2 of run 78 is stored, ended,
// with its production job successful. A `completed` delivery of attempt 1 is read while GitHub
// answers run 78 ended and its production job failed, naming no attempt on either. The answer cannot
// be ordered against attempt 2, so the stored run stays attempt 2, which is not the answer's
// attempt: the read lists no jobs, writes nothing over attempt 2's job, and stays owed as behind.
// Negative control: a read that lists and writes the jobs whatever attempt the stored run holds
// stores the failed job, which it takes as attempt 2's.
func TestAJobsListingNamingNoAttemptLeavesTheStoredAttemptsJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 0, list: func(attempt int) (int, []any) {
		return 1, []any{edgeJob(edgeReleaseJob, "failure", attempt)}
	}}
	fake := edgeJobsGitHub(t, run)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	started := time.Date(2024, 1, 1, 9, 0, 0, 0, time.UTC)
	ended := started.Add(time.Hour)
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: "acme/widgets", RunID: 78, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", 78), HeadCommitAt: started,
		StartedAt: started, CompletedAt: &ended, Conclusion: new(DeliveryRunConclusionSuccess),
		URL: "https://github.com/acme/widgets/actions/runs/78", RunAttempt: new(2),
	}); err != nil {
		t.Fatalf("store attempt 2 of run 78: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 78, []DeliveryRunJob{{
		Repo: "acme/widgets", RunID: 78, Name: edgeReleaseJob, StartedAt: &started, CompletedAt: &ended, Conclusion: new(DeliveryJobConclusionSuccess),
	}}, true); err != nil {
		t.Fatalf("store attempt 2's production job: %v", err)
	}

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"),
		"delivery-completed", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)
	failed, succeeded := count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "failure"), count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success")
	if failed != 0 || succeeded != 1 {
		t.Errorf("run 78 holds its production job failed %d times and successful %d times after a listing naming no attempt, want 0 and 1: the listing wrote over attempt 2's job", failed, succeeded)
	}
	if got := count(t, ctx, pool, edgeOwedRuns+` and reason = 'behind'`); got != 1 {
		t.Errorf("run 78's read is owed as behind %d times after a listing it could not order, want 1", got)
	}
}

// TestAJobsListingOfACompletedRunThatIsNotSettledStaysOwed: a `completed` delivery of run 78 is read
// while GitHub reports the run completed and answers its jobs with a listing short of its total,
// with the production job still running, or with a listing whose total a repeated job meets while
// the production job is missing. The run is stored, and the read stays owed as behind,
// since that listing is no account of the run's jobs. Every write records its delivery, which
// decides nothing, so once GitHub lists the jobs whole and finished, a replay of the same delivery
// stores the production job and ends the owe. A re-run's listing, as GitHub's latest listing
// answers a re-run of failed jobs, names the new attempt on every job, the kept build job among
// them with its first start, and settles at once.
// Negative controls: a read that finishes on any listing GitHub answers 200 ends the owe on the
// short or unfinished listing; one whose replay skips the write its delivery recorded before never
// stores the production job finished; a read that takes the kept build job for another attempt's
// leaves the re-run owed for good.
func TestAJobsListingOfACompletedRunThatIsNotSettledStaysOwed(t *testing.T) {
	t.Parallel()
	whole := func(attempt int) (int, []any) {
		return 2, []any{edgeJob("build", "success", attempt), edgeJob(edgeReleaseJob, "success", attempt)}
	}
	for _, c := range []struct {
		name    string
		attempt int
		first   func(attempt int) (int, []any)
		settled bool
	}{
		{"a listing short of its total", 1, func(attempt int) (int, []any) {
			return 2, []any{edgeJob("build", "success", attempt)}
		}, false},
		{"a listing with a job still running", 1, func(attempt int) (int, []any) {
			return 2, []any{edgeJob("build", "success", attempt), edgeJob(edgeReleaseJob, "", attempt)}
		}, false},
		{"a listing whose total a repeated job meets", 1, func(attempt int) (int, []any) {
			return 2, []any{edgeJob("build", "success", attempt), edgeJob("build", "success", attempt)}
		}, false},
		{"a re-run's listing with a job an earlier attempt ran", 2, func(attempt int) (int, []any) {
			return 2, []any{edgeJob("build", "success", attempt), edgeJob(edgeReleaseJob, "success", attempt)}
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			run := &edgeJobsRun{attempt: c.attempt, list: c.first}
			fake := edgeJobsGitHub(t, run)
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
				loadedSettingsCache(t, ctx, pool), NewAttributor()))
			awaitBoundDurable(t, natsClient)
			topic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")
			envelope := edgeRunEnvelope(settings.DeployWorkflowPath, "completed", c.attempt)

			publishDelivery(t, natsClient, topic, "delivery-completed", envelope)
			awaitAcknowledged(t, natsClient)
			if got := count(t, ctx, pool, edgeCompletedRuns); got != 1 {
				t.Fatalf("control: the completed delivery left %d completed rows of run 78, want 1", got)
			}
			if c.settled {
				if owed, succeeded := count(t, ctx, pool, edgeOwedRuns), count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success"); owed != 0 || succeeded != 1 {
					t.Errorf("a re-run's whole, finished listing left %d owed reads of run 78 and %d successful production jobs, want 0 and 1: the job attempt 1 ran keeps the read owed", owed, succeeded)
				}
				return
			}
			if got := count(t, ctx, pool, edgeOwedCompleted+` and reason = 'behind'`); got != 1 {
				t.Fatalf("run 78's completion is owed as behind %d times after a listing that is no account of its jobs, want 1", got)
			}

			run.set(func(r *edgeJobsRun) { r.list = whole })
			publishDelivery(t, natsClient, topic, "delivery-completed", envelope)
			awaitAcknowledged(t, natsClient)
			if owed, succeeded := count(t, ctx, pool, edgeOwedRuns), count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success"); owed != 0 || succeeded != 1 {
				t.Errorf("a replay of delivery-completed once GitHub listed the jobs whole left %d owed reads of run 78 and %d successful production jobs, want 0 and 1: the unsettled listing recorded the delivery's jobs effect, and the replay skipped the write", owed, succeeded)
			}
		})
	}
}

// TestAScanCountsTheJobsItAloneBrought: the deploy listing names runs 92 to 95, each completed and
// stored already, and GitHub lists each run's build and production jobs. Run 92 has no job stored
// and no read owed. Run 93's build job is stored as the job events' read (JobIntake) left it while
// the run ran, its production job left out, and no read is owed. Run 94 has no job stored and a
// read owed. Run 95's jobs are stored as GitHub lists them, with no final listing. The scan reads the
// jobs of all four, since no final listing covers any, and counts runs 92's and 93's as jobs it
// alone brought: run 94's owed read would have brought its jobs, and run 95's read wrote no job row.
// Negative control: a count that reads only run rows and owed reads counts none of them.
func TestAScanCountsTheJobsItAloneBrought(t *testing.T) {
	// Not parallel: it replaces the process's default logger, which the reconcile logs its tallies to (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	recentAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	recent := recentAt.Format(time.RFC3339)
	ids := []int64{92, 93, 94, 95}
	handlers := map[string]http.HandlerFunc{
		deployRunsRoute: func(w http.ResponseWriter, _ *http.Request) {
			var runs []map[string]any
			for _, id := range ids {
				runs = append(runs, map[string]any{
					"id": id, "run_attempt": 1, "head_sha": fmt.Sprintf("%040x", id), "html_url": fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
					"status": "completed", "conclusion": "success", "run_started_at": recent, "created_at": recent, "updated_at": recent,
					"head_commit": map[string]any{"timestamp": recent}, "pull_requests": []any{},
				})
			}
			mustEncode(t, w, map[string]any{"total_count": len(runs), "workflow_runs": runs})
		},
	}
	for _, id := range ids {
		handlers[fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", id)] = func(w http.ResponseWriter, r *http.Request) {
			var jobs []any
			for _, name := range []string{"build", edgeReleaseJob} {
				jobs = append(jobs, map[string]any{"name": name, "status": "completed", "conclusion": "success", "run_attempt": 1,
					"started_at": recent, "completed_at": recent})
			}
			if page := r.URL.Query().Get("page"); page != "" && page != "1" {
				jobs = []any{}
			}
			mustEncode(t, w, map[string]any{"total_count": 2, "jobs": jobs})
		}
	}
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, handlers)
	for _, id := range ids {
		if err := UpsertRun(ctx, pool, DeliveryRun{
			Repo: "acme/widgets", RunID: id, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", id), HeadCommitAt: recentAt,
			StartedAt: recentAt, CreatedAt: &recentAt, CompletedAt: &recentAt, Conclusion: new(DeliveryRunConclusionSuccess),
			URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id), RunAttempt: new(1),
		}); err != nil {
			t.Fatalf("store run %d: %v", id, err)
		}
	}
	stored := func(id int64, names ...string) {
		t.Helper()
		var jobs []DeliveryRunJob
		for _, name := range names {
			jobs = append(jobs, DeliveryRunJob{Repo: "acme/widgets", RunID: id, Name: name, StartedAt: &recentAt, CompletedAt: &recentAt,
				Conclusion: new(DeliveryJobConclusionSuccess)})
		}
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, jobs, true); err != nil {
			t.Fatalf("store run %d's jobs %v: %v", id, names, err)
		}
	}
	stored(93, "build")
	stored(95, "build", edgeReleaseJob)
	if err := writeOwedRead(ctx, pool, owedRead{
		owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 94}, runKind: DeliveryRunKindDeploy,
		need: runObligation{attempt: new(int64(1)), completed: true}, reason: OwedReadFailure, deliveryID: "delivery-94",
	}, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatalf("owe run 94's read for a day from now: %v", err)
	}
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	tallies := edgeTallies(t, &logged)
	if len(tallies) != 1 {
		t.Fatalf("the pass logged %d tallies of its scans, want 1", len(tallies))
	}
	group := edgeScan(t, tallies[0], "deploy_runs")
	if group["status"] != "finished" || group["recovered"] != float64(0) || group["jobs_read"] != float64(4) || group["jobs_recovered"] != float64(2) || group["jobs_unknown"] != float64(0) {
		t.Errorf("the deploy scan's tally = %v, want it finished, no run row recovered, the jobs of 4 runs read and those of 2 recovered", group)
	}
	for _, id := range []int64{92, 93} {
		if _, found := logtest.LineWhere(logtest.JSONLines(t, logged.String()), func(line map[string]any) bool {
			return line["msg"] == "dispatch delivery: a scan stored jobs no event or owed read brought" && line["run_id"] == float64(id)
		}); !found {
			t.Errorf("the pass logged no line naming run %d, whose jobs its deploy scan alone brought", id)
		}
	}
}

// edgePullRequest42 is GitHub's answer for merged pull request #42 of acme/widgets labelled label,
// merged at merged.
func edgePullRequest42(label, merged string) map[string]any {
	return map[string]any{
		"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
		"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": label}},
		"created_at": "2024-01-01T00:00:00Z", "merged_at": merged,
		"merge_commit_sha": fmt.Sprintf("%040x", 4242), "additions": 10, "deletions": 2, "body": "",
		"head": map[string]any{"ref": "topic/widget"},
	}
}

// edgeCommits42 answers #42's one commit.
func edgeCommits42(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
	}
}

// edgeClosed42 is the `closed` envelope of #42's merge at merged.
func edgeClosed42(merged string) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "state": "closed", "repo": "acme/widgets", "number": "42",
		"title": "feat: a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": merged, "merged_at": merged,
	}
}

// TestAReplayedMergeWhoseRowWasDeletedStaysOwed: a `closed` delivery of merged pull request #42
// stores its complete row, and a later read deletes it, as one that found #42 outside the
// population would. A read of #42 that GitHub fails is then owed, and the first delivery comes
// again, as the redelivery sweep brings one. Its write of #42 is an effect it applied already, so
// it writes nothing, and no row of #42 is stored: its read stays owed (mergeStoredAs), and the
// reconcile's repair stores #42's complete row.
// Negative control: a read that finishes on its write alone ends the owe while no row of #42 is
// stored, and nothing reads #42 again.
func TestAReplayedMergeWhoseRowWasDeletedStaysOwed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	var failing atomic.Bool
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		mustEncode(t, w, edgePullRequest42("non-task", "2024-01-01T02:00:00Z"))
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", edgeCommits42(t))
	answerGitHub(t, fake, nil)
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
	topic := contracts.GithubResourceSubject("acme", "widgets", "pr", "42")
	closed := edgeClosed42("2024-01-01T02:00:00Z")
	const (
		owedMerge = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'merge' and number = 42`
		pullRows  = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42 and not partial`
	)

	publishDelivery(t, natsClient, topic, "delivery-merge", closed)
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, pullRows); got != 1 {
		t.Fatalf("control: the merge's read left %d complete rows of #42, want 1", got)
	}
	read, err := takeMergeRead(ctx, pool, "acme/widgets", 42)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deletePullRequestAsRead(ctx, pool, read); err != nil {
		t.Fatalf("delete #42 as a later read would: %v", err)
	}
	failing.Store(true)
	publishDelivery(t, natsClient, topic, "delivery-merge-again", closed)
	awaitAcknowledged(t, natsClient)
	if rows, owed := count(t, ctx, pool, pullRows), count(t, ctx, pool, owedMerge); rows != 0 || owed != 1 {
		t.Fatalf("control: a read GitHub failed after #42's row was deleted left %d complete rows and %d owed reads of it, want 0 and 1", rows, owed)
	}

	failing.Store(false)
	publishDelivery(t, natsClient, topic, "delivery-merge", closed)
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, owedMerge); got != 1 {
		t.Fatalf("#42's read is owed %d times after a replay of delivery-merge, whose write of #42 that delivery applied before, want 1: the replay ended the owe while no row of #42 is stored", got)
	}
	pass()
	if rows, owed := count(t, ctx, pool, pullRows), count(t, ctx, pool, owedMerge); rows != 1 || owed != 0 {
		t.Errorf("the repair after the replay left %d complete rows and %d owed reads of #42, want 1 and 0", rows, owed)
	}
}

// TestALateSearchAnswerLeavesANewerDeletionStanding: the reconcile's merged-PR search finds merged
// pull request #42 labelled `non-task`, and that answer reaches the pass only after #42 was
// labelled `task` and a `closed` delivery's read, which began after the search, found it outside
// the population and deleted its row. The search's partial row claims the ticket the pass took
// before it searched, so it brings no row of #42 back.
// Negative control: a partial row written under no ticket brings #42 back, and the pass's
// completion of partial rows, which does not classify, stores it complete.
func TestALateSearchAnswerLeavesANewerDeletionStanding(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	recent := time.Now().UTC().Add(-time.Minute).Truncate(time.Second).Format(time.RFC3339)
	held, release := make(chan struct{}), make(chan struct{})
	var searches, pullReads atomic.Int32
	var answered atomic.Bool
	fake := newFakeGitHub(t)
	// Registered after the fake's own close, so it runs first: a held search never keeps the close waiting.
	releaseHeld := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHeld)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, r *http.Request) {
			// The search's first answer as GitHub gave it, #42 labelled non-task; it reaches the
			// pass once the intake's read has deleted #42.
			first := searches.Add(1) == 1
			if first {
				close(held)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			node := searchNodeJSON(42, "feat: a widget", "octocat", recent, recent)
			node["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "non-task"}}}
			mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
			if first {
				answered.Store(true)
			}
		},
	})
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		pullReads.Add(1)
		mustEncode(t, w, edgePullRequest42("task", recent))
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", edgeCommits42(t))
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
	const pullRows = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42`

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		pass()
	}()
	select {
	case <-held:
	case <-passed:
		t.Fatal("control: the pass ended without searching")
	}
	publishDelivery(t, natsClient, contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), "delivery-merge", edgeClosed42(recent))
	awaitAcknowledged(t, natsClient)
	if reads, rows := pullReads.Load(), count(t, ctx, pool, pullRows); reads == 0 || rows != 0 {
		releaseHeld()
		<-passed
		t.Fatalf("control: the closed delivery's read of #42, labelled task, read GitHub %d times and left %d rows of #42, want at least once and 0", reads, rows)
	}
	releaseHeld()
	<-passed

	if !answered.Load() {
		t.Fatal("control: GitHub never sent the search's held answer")
	}
	if got := count(t, ctx, pool, pullRows); got != 0 {
		t.Errorf("#42 has %d rows once the search's late answer landed, want none: the search brought back the row a read that began after it deleted", got)
	}
}

// TestASearchThatWritesNothingStillOrdersAnOlderDelete: merged pull request #42 is stored complete,
// and a read of it is owed but not yet due. A `labeled` delivery reads #42 at once, since its read
// is owed, and GitHub's answer, #42 labelled `task`, outside the population, is held. A reconcile
// pass then runs: its merged-PR search, whose ticket is later, finds #42 labelled `non-task`, and
// its partial row over the complete one changes nothing, but its claim stands. The held answer then
// lands: its delete is refused, the row as stored disagrees with it, and the read stays owed.
// Negative control: a search that claims nothing where its write changes nothing lets the older
// answer delete #42 and end the owe, against the search's newer answer.
func TestASearchThatWritesNothingStillOrdersAnOlderDelete(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	recent := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	held, release := make(chan struct{}), make(chan struct{})
	var pullReads, searches atomic.Int32
	var answered atomic.Bool
	fake := newFakeGitHub(t)
	// Registered after the fake's own close, so it runs first: a held read never keeps the close waiting.
	releaseHeld := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHeld)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
			searches.Add(1)
			node := searchNodeJSON(42, "feat: a widget", "octocat", recent.Format(time.RFC3339), recent.Format(time.RFC3339))
			node["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "non-task"}}}
			mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
		},
	})
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, r *http.Request) {
		// The label's read, the first of #42: GitHub's answer as it gave it, #42 labelled task,
		// reaches it once the pass has searched.
		first := pullReads.Add(1) == 1
		if first {
			close(held)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		mustEncode(t, w, edgePullRequest42("task", recent.Format(time.RFC3339)))
		if first {
			answered.Store(true)
		}
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", edgeCommits42(t))
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
	created := recent.Add(-time.Hour)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 42, Title: "feat: a widget", URL: "https://github.com/acme/widgets/pull/42",
		Author: "octocat", CreatedAt: &created, MergedAt: &recent, MergeCommitSHA: new(fmt.Sprintf("%040x", 4242)),
		Attribution: &AttributionInputs{},
	}); err != nil {
		t.Fatalf("seed #42's complete row: %v", err)
	}
	if err := writeOwedRead(ctx, pool, owedRead{
		owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadMerge, number: 42}, reason: OwedReadFailure, deliveryID: "delivery-merge",
	}, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatalf("owe #42's read for a day from now: %v", err)
	}
	const (
		owedMerge = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'merge' and number = 42`
		pullRows  = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42 and not partial`
	)

	labeled := edgeClosed42(recent.Format(time.RFC3339))
	labeled["action"] = "labeled"
	publishDelivery(t, natsClient, contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), "delivery-label", labeled)
	testwait.Receive(t, "the label's read of #42", held)
	pass()
	if got, rows := searches.Load(), count(t, ctx, pool, pullRows); got == 0 || rows != 1 {
		releaseHeld()
		awaitAcknowledged(t, natsClient)
		t.Fatalf("control: the pass while the label's read was held searched %d times and left %d complete rows of #42, want at least once and 1", got, rows)
	}
	releaseHeld()
	awaitAcknowledged(t, natsClient)

	if !answered.Load() {
		t.Fatal("control: GitHub never sent the label's held answer")
	}
	if rows, owed := count(t, ctx, pool, pullRows), count(t, ctx, pool, owedMerge+` and reason = 'behind'`); rows != 1 || owed != 1 {
		t.Errorf("once the label's older answer, #42 labelled task, landed, #42 has %d complete rows and its read is owed as behind %d times, want 1 and 1: the search's claim was dropped, and the older answer deleted the row the search found in the population", rows, owed)
	}
}

// TestAnOweTheDatabaseDidNotTakeIsHandedBackPastTheCapUntilItIsWritten: a `completed` delivery of
// run 78 whose read GitHub fails arrives while the owed reads' table is away, so its owe cannot be
// written either. The envelope is handed back past the cap a head row has (two deliveries here,
// headWriteMaxDeliveries), never acknowledged and never logged as spent, and once the table is
// back its next delivery owes the read under that delivery and is acknowledged.
// Negative control: a deliver that holds this hand-back to the head row's cap acknowledges the
// envelope at its second delivery, and the owed read is never written.
func TestAnOweTheDatabaseDidNotTakeIsHandedBackPastTheCapUntilItIsWritten(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	logs := captureIntakeLogs(t)
	run := &edgeRun{}
	run.answer(1, false, true)
	fake := edgeRunGitHub(t, run)
	if _, err := pool.Exec(ctx, `alter table delivery_reads_owed rename to delivery_reads_owed_away`); err != nil {
		t.Fatalf("take the owed reads' table away: %v", err)
	}
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	const guid = "delivery-unowed"
	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"), guid,
		edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	var delivered uint64
	waitFor(t, func() bool {
		delivered = deliveryConsumerInfo(t, natsClient).Delivered.Consumer - before
		return delivered >= 5
	}, func() string {
		return fmt.Sprintf("the envelope was delivered %d time(s), not past the cap of 2: an owe the database did not take was acknowledged at the cap", delivered)
	})
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["delivery_guid"] == guid {
			t.Fatalf("the intake gave up on an owe the database did not take: %v", record)
		}
	}

	if _, err := pool.Exec(ctx, `alter table delivery_reads_owed_away rename to delivery_reads_owed`); err != nil {
		t.Fatalf("put the owed reads' table back: %v", err)
	}
	awaitAcknowledged(t, natsClient)
	var deliveryID, reason string
	var completed bool
	if err := pool.QueryRow(ctx, `select delivery_id, reason, completed from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 78`).
		Scan(&deliveryID, &reason, &completed); err != nil || deliveryID != guid || reason != "failure" || !completed {
		t.Fatalf("the read owed once the table was back = delivery %q, reason %q, completed %t, %v; want %s's failure, its completion owed", deliveryID, reason, completed, err, guid)
	}
}

// TestAnOwePostgresRefusesIsAcknowledgedAtTheCap: a `completed` delivery of run 78 whose read
// GitHub fails names a delivery GUID holding a NUL byte, which Postgres refuses in any text column,
// so no delivery of it can write its owe. It is handed back under the cap a head row has, two
// deliveries here, and then acknowledged with an ERROR naming it, as a head row that cannot be
// written is: no envelope holds the intake's in-flight window for ever.
// Negative control: a deliver that hands every unwritten owe back under no cap delivers the
// envelope for ever, and the wait for its acknowledgement gives up.
func TestAnOwePostgresRefusesIsAcknowledgedAtTheCap(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	logs := captureIntakeLogs(t)
	run := &edgeRun{}
	run.answer(1, false, true)
	fake := edgeRunGitHub(t, run)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	const guid = "delivery-\x00-refused"
	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"), guid,
		edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)
	if delivered := deliveryConsumerInfo(t, natsClient).Delivered.Consumer - before; delivered != 2 {
		t.Errorf("the envelope whose owe Postgres refused was delivered %d times, want the cap's 2", delivered)
	}
	spent := false
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["delivery_guid"] == guid {
			spent = true
		}
	}
	if !spent {
		t.Errorf("the intake acknowledged the envelope whose owe Postgres refused with no ERROR naming its delivery: %v", logs())
	}
	if got := count(t, ctx, pool, edgeOwedRuns); got != 0 {
		t.Errorf("run 78's read is owed %d times though Postgres refused its owe, want none", got)
	}
}

// edgeTallies is every line of the scans' tallies in logged, in order.
func edgeTallies(t *testing.T, logged *logtest.Buffer) []map[string]any {
	t.Helper()
	var tallies []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == "dispatch delivery: what the scans stored that no event or owed read brought" {
			tallies = append(tallies, line)
		}
	}
	return tallies
}

// edgeScan is the group of tally that names scan, failing t where the line holds none.
func edgeScan(t *testing.T, tally map[string]any, scan string) map[string]any {
	t.Helper()
	group, ok := tally[scan].(map[string]any)
	if !ok {
		t.Fatalf("the scans' tally holds %s as %v, not the scan's own status and counts: %v", scan, tally[scan], tally)
	}
	return group
}

// TestAScanCountsAFactNoEventBroughtHoweverRecent: the merged-PR search finds pull request #43,
// merged a minute before the pass, and the deploy listing names run 91, completed a minute before
// it, neither stored nor owed. The pass counts each as a fact its scan alone brought, and as
// lagging, since its event may still be on its way, logs each with its age, and logs both scans
// finished.
// Negative control: a count that waits for a fact to pass the intake's ack wait skips both, and the
// scan stores them meanwhile, so no pass ever counts them.
func TestAScanCountsAFactNoEventBroughtHoweverRecent(t *testing.T) {
	// Not parallel: it replaces the process's default logger, which the reconcile logs its tallies to (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	recent := time.Now().UTC().Add(-time.Minute).Truncate(time.Second).Format(time.RFC3339)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
			node := searchNodeJSON(43, "feat: a recent merge", "octocat", recent, recent)
			node["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "non-task"}}}
			mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
		},
		deployRunsRoute: func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{
				"id": 91, "run_attempt": 1, "head_sha": fmt.Sprintf("%040x", 91), "html_url": "https://github.com/acme/widgets/actions/runs/91",
				"status": "completed", "conclusion": "success", "run_started_at": recent, "created_at": recent, "updated_at": recent,
				"head_commit": map[string]any{"timestamp": recent}, "pull_requests": []any{},
			}}})
		},
	})
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	tallies := edgeTallies(t, &logged)
	if len(tallies) != 1 {
		t.Fatalf("the pass logged %d tallies of its scans, want 1", len(tallies))
	}
	for _, scan := range []string{"merged_pull_requests", "deploy_runs"} {
		group := edgeScan(t, tallies[0], scan)
		examined, _ := group["examined"].(float64)
		if group["status"] != "finished" || examined < 1 || group["recovered"] != float64(1) || group["lagging"] != float64(1) || group["unknown"] != float64(0) {
			t.Errorf("the %s scan's tally = %v, want it finished, the fact a minute old it alone brought examined, recovered and lagging", scan, group)
		}
		if _, found := logtest.LineWhere(logtest.JSONLines(t, logged.String()), func(line map[string]any) bool {
			return line["msg"] == "dispatch delivery: a scan stored a fact no event or owed read brought" && line["scan"] == scan &&
				line["lagging"] == true && line["age"] != nil
		}); !found {
			t.Errorf("the pass logged no line naming the lagging fact its %s scan alone brought, with its age", scan)
		}
	}
}

// TestAScanThatFailedOrNeverRanNeverReadsAsFindingNothing: a pass with no delivery settings runs
// no scan, and its tally logs each skipped, with why. A pass whose merged-PR search GitHub answers
// with a 500 logs that scan failed, with its error, beside the deploy listing that answered nothing,
// which logs finished with nothing examined and nothing recovered.
// Negative control: a tally logged only as counts reads the failed search and the skipped scans as
// zero, and a pass with no settings logs no tally at all.
func TestAScanThatFailedOrNeverRanNeverReadsAsFindingNothing(t *testing.T) {
	// Not parallel: it replaces the process's default logger, which the reconcile logs its tallies to (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
		},
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)
	seedDeliverySettings(t, ctx, pool)
	reconcile.runOnce(ctx)

	tallies := edgeTallies(t, &logged)
	if len(tallies) != 2 {
		t.Fatalf("two passes logged %d tallies of their scans, want one each: a pass that ran no scan logged none", len(tallies))
	}
	for _, scan := range []string{"merged_pull_requests", "deploy_runs", "pr_checks_runs"} {
		if group := edgeScan(t, tallies[0], scan); group["status"] != "skipped" || group["reason"] == "" {
			t.Errorf("the %s scan of a pass with no settings reads %v, want skipped with why", scan, group)
		}
	}
	if group := edgeScan(t, tallies[1], "merged_pull_requests"); group["status"] != "failed" || group["reason"] == "" {
		t.Errorf("a merged-PR search GitHub answered with a 500 reads %v, want failed with its error, never a scan that found nothing", group)
	}
	if group := edgeScan(t, tallies[1], "deploy_runs"); group["status"] != "finished" || group["examined"] != float64(0) || group["recovered"] != float64(0) {
		t.Errorf("control: a deploy listing that answered nothing reads %v, want finished with nothing examined and nothing recovered", group)
	}
}

// TestAWholeReadRecreatingARowAnOlderReadDeletedMarksItsInputsStale: merged pull request #42 is
// stored with the body trailer ABC-1. Three reads of it take tickets in turn: one that will find
// #42 outside the population, a whole read that will find it in with the trailer ABC-2, and the
// attribution backfill, which stores ABC-3 first and ends the stale mark. The first read then
// deletes #42, the backfill's ABC-3 with it, and the whole read stores #42 again. It stores its own
// ABC-2, since no row holds the backfill's inputs any more, and marks them stale, so the backfill
// reads the text again.
// Negative control: a recreated row whose inputs carry no stale mark is credited by ABC-2, an older
// text than the one the backfill read, and no pass reads it again.
func TestAWholeReadRecreatingARowAnOlderReadDeletedMarksItsInputsStale(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	merged := time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC)
	created := merged.Add(-2 * time.Hour)
	row := func(key string) DeliveryPullRequest {
		return DeliveryPullRequest{
			Repo: "acme/widgets", Number: 42, Title: "feat: a widget", URL: "https://github.com/acme/widgets/pull/42",
			Author: "octocat", CreatedAt: &created, MergedAt: &merged, MergeCommitSHA: new(fmt.Sprintf("%040x", 4242)),
			Attribution: &AttributionInputs{BodyTrailerKeys: []string{key}},
		}
	}
	if err := UpsertPullRequest(ctx, pool, row("ABC-1")); err != nil {
		t.Fatalf("seed #42: %v", err)
	}
	var reads [3]mergeRead
	for i := range reads {
		read, err := takeMergeRead(ctx, pool, "acme/widgets", 42)
		if err != nil {
			t.Fatal(err)
		}
		reads[i] = read
	}
	outside, whole, backfill := reads[0], reads[1], reads[2]
	var listed time.Time
	if err := pool.QueryRow(ctx, `select updated_at from delivery_pull_requests where repo = 'acme/widgets' and number = 42`).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	if err := StoreAttributionInputs(ctx, pool, "acme/widgets", 42, &backfill, listed, AttributionInputs{BodyTrailerKeys: []string{"ABC-3"}}, nil, nil); err != nil {
		t.Fatalf("store the backfill's inputs: %v", err)
	}
	const keys = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42 and attribution_body_trailer_keys = $1::text[] and attribution_inputs_stale = $2`
	if got := count(t, ctx, pool, keys, []string{"ABC-3"}, false); got != 1 {
		t.Fatalf("control: the backfill left %d rows of #42 naming ABC-3 with the stale mark ended, want 1", got)
	}
	if _, err := deletePullRequestAsRead(ctx, pool, outside); err != nil {
		t.Fatalf("delete #42 as the read that found it outside the population: %v", err)
	}
	if err := upsertPullRequestAsRead(ctx, pool, row("ABC-2"), whole); err != nil {
		t.Fatalf("store #42 as the whole read: %v", err)
	}
	if got := count(t, ctx, pool, keys, []string{"ABC-2"}, true); got != 1 {
		t.Errorf("#42 has %d rows naming the whole read's ABC-2 under the stale mark, want 1: the recreated row is credited by an older text than the backfill read, and nothing reads it again", got)
	}
}

// TestAMixedAttemptListingNeverReplacesTheLaterAttemptsJobs: attempt 2 of run 78 is stored, ended,
// with its production job successful or with no job stored. A `completed` delivery of attempt 2 is
// read while GitHub answers run 78 ended at attempt 2, and its paginated jobs listing straddles a
// re-run's start: the production job comes back as attempt 1's, failed, beside attempt 2's build
// job, under one total. Where the production job's stored row holds attempt 2, a later version,
// the write leaves it as it was (upsertRunJobs). Either way the listing names two attempts, so the
// read stays owed as behind, and the repair reads the jobs again.
// Negative controls: a write ordered by the listing's greatest attempt stores attempt 1's failed
// job over attempt 2's; a read that finishes on a whole listing whatever attempts its jobs name
// ends the owe with attempt 1's job stored as the run's.
func TestAMixedAttemptListingNeverReplacesTheLaterAttemptsJobs(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{true, false} {
		name := "over attempt 2's stored job"
		if !stored {
			name = "over no stored job"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			run := &edgeJobsRun{attempt: 2, list: func(attempt int) (int, []any) {
				return 2, []any{edgeJob("build", "success", attempt), edgeJob(edgeReleaseJob, "failure", 1)}
			}}
			fake := edgeJobsGitHub(t, run)
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
				loadedSettingsCache(t, ctx, pool), NewAttributor()))
			awaitBoundDurable(t, natsClient)
			started := time.Date(2024, 1, 1, 7, 0, 0, 0, time.UTC)
			ended := started.Add(time.Hour)
			if err := UpsertRun(ctx, pool, DeliveryRun{
				Repo: "acme/widgets", RunID: 78, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", 78), HeadCommitAt: started,
				StartedAt: started, CompletedAt: &ended, Conclusion: new(DeliveryRunConclusionSuccess),
				URL: "https://github.com/acme/widgets/actions/runs/78", RunAttempt: new(2),
			}); err != nil {
				t.Fatalf("store attempt 2 of run 78: %v", err)
			}
			if stored {
				if err := UpsertRunJobs(ctx, pool, "acme/widgets", 78, []DeliveryRunJob{{
					Repo: "acme/widgets", RunID: 78, Name: edgeReleaseJob, StartedAt: &started, CompletedAt: &ended, Conclusion: new(DeliveryJobConclusionSuccess),
				}}, true); err != nil {
					t.Fatalf("store attempt 2's production job: %v", err)
				}
			}

			publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"),
				"delivery-completed", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
			awaitAcknowledged(t, natsClient)
			run.mu.Lock()
			listings := run.listings
			run.mu.Unlock()
			if listings == 0 {
				t.Fatal("control: the read listed no jobs of run 78")
			}
			if failed, succeeded := count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "failure"), count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success"); stored && (failed != 0 || succeeded != 1) {
				t.Errorf("run 78 holds its production job failed %d times and successful %d times after a listing that straddled a re-run, want 0 and 1: attempt 1's job replaced attempt 2's", failed, succeeded)
			}
			if got := count(t, ctx, pool, edgeOwedRuns+` and reason = 'behind'`); got != 1 {
				t.Errorf("run 78's read is owed as behind %d times after a listing naming two attempts, want 1", got)
			}
		})
	}
}

// TestARunReRunWhileItsJobsAreListedStaysOwed: a `completed` delivery of attempt 1 of run 78 is owed
// after GitHub fails its read. The reconcile's repair reads attempt 1 ended, and its listing of
// attempt 1's jobs, whole and finished, is held. Attempt 2 is then stored, ended, with no job yet.
// The held listing lands and writes attempt 1's job, which no stored row outranks, but the stored run
// has moved to attempt 2 meanwhile, so the jobs are no listing of the stored attempt and the read
// stays owed as behind.
// Negative control: a read that does not read the run back after its jobs ends the owe with
// attempt 1's job stored beside attempt 2.
func TestARunReRunWhileItsJobsAreListedStaysOwed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 1, failing: true, held: make(chan struct{}), release: make(chan struct{}),
		list: func(attempt int) (int, []any) {
			return 1, []any{edgeJob(edgeReleaseJob, "success", attempt)}
		}}
	fake := edgeJobsGitHub(t, run)
	// Registered after the fake's own close, so it runs first: a held listing never keeps the close waiting.
	releaseHeld := sync.OnceFunc(func() { close(run.release) })
	t.Cleanup(releaseHeld)
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"),
		"delivery-completed", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeOwedCompleted); got != 1 {
		t.Fatalf("control: a completed delivery GitHub failed the read of left %d owed completions of run 78, want 1", got)
	}

	run.set(func(r *edgeJobsRun) { r.failing, r.hold = false, true })
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		pass()
	}()
	select {
	case <-run.held:
	case <-passed:
		t.Fatal("control: the repair's pass ended without listing run 78's jobs")
	}
	started := time.Date(2024, 1, 1, 9, 0, 0, 0, time.UTC)
	ended := started.Add(time.Hour)
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: "acme/widgets", RunID: 78, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", 78), HeadCommitAt: started,
		StartedAt: started, CompletedAt: &ended, Conclusion: new(DeliveryRunConclusionSuccess),
		URL: "https://github.com/acme/widgets/actions/runs/78", RunAttempt: new(2),
	}); err != nil {
		releaseHeld()
		<-passed
		t.Fatalf("store attempt 2 of run 78: %v", err)
	}
	releaseHeld()
	<-passed

	if got := count(t, ctx, pool, edgeOwedRuns+` and reason = 'behind'`); got != 1 {
		t.Errorf("run 78's read is owed as behind %d times once attempt 1's jobs landed after attempt 2 was stored, want 1: the read ended on jobs of an attempt the stored run had passed", got)
	}
}

// TestAReplayAfterAMissedReRunStoresTheReRunWhole: delivery A of attempt 1 of run 78 stores attempt
// 1, ended, with its production job failed. Run 78 is re-run, and attempt 2 ends with its production
// job successful, but no delivery of it reaches Dispatch. A comes again, as the redelivery sweep
// brings it, while GitHub answers attempt 2. The run write applies attempt 2 though A wrote the run
// before, since the record of A's write decides nothing (appliedMonotonic), and the read then stores
// attempt 2's jobs: run 78 holds attempt 2, ended, with its production job successful, and nothing
// is owed.
// Negative control: a run write that skips a delivery's second write leaves run 78 at attempt 1,
// beside attempt 2's job or with no job of attempt 2 stored.
func TestAReplayAfterAMissedReRunStoresTheReRunWhole(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 1, list: func(attempt int) (int, []any) {
		conclusion := "success"
		if attempt == 1 {
			conclusion = "failure"
		}
		return 1, []any{edgeJob(edgeReleaseJob, conclusion, attempt)}
	}}
	fake := edgeJobsGitHub(t, run)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	topic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")
	const attemptTwoEnded = `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and run_attempt = 2 and completed_at is not null`

	publishDelivery(t, natsClient, topic, "delivery-a", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)
	if failed := count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "failure"); failed != 1 {
		t.Fatalf("control: delivery A of attempt 1 left %d failed production jobs of run 78, want 1", failed)
	}

	run.set(func(r *edgeJobsRun) { r.attempt = 2 })
	publishDelivery(t, natsClient, topic, "delivery-a", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)
	ended, succeeded, owed := count(t, ctx, pool, attemptTwoEnded), count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success"), count(t, ctx, pool, edgeOwedRuns)
	if ended != 1 || succeeded != 1 || owed != 0 {
		t.Errorf("delivery A again, once GitHub answered attempt 2, left %d rows of run 78 at attempt 2 ended, %d successful production jobs and %d owed reads, want 1, 1 and 0", ended, succeeded, owed)
	}
}

// TestAnOweThatAdvancesNearItsExpiryIsReadNotDropped: a read of attempt 1 of run 78 was owed just
// under 28 days ago. A read of attempt 2's completion is then owed on the same row. That is a fact
// the row did not owe, so its expiry starts again (writeOwedRead): a drop of every row first owed
// 28 days before a moment just past the first owe's expiry keeps the row, and the repair then reads
// attempt 2 and ends it.
// Negative control: an owe that keeps the row's first owed_at is dropped unread.
func TestAnOweThatAdvancesNearItsExpiryIsReadNotDropped(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	run := &edgeRun{}
	run.answer(2, true, false)
	fake := edgeRunGitHub(t, run)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()))
	now := time.Now()
	owe := func(attempt int64, completed bool, at time.Time) {
		t.Helper()
		if err := writeOwedRead(ctx, pool, owedRead{
			owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 78}, runKind: DeliveryRunKindDeploy,
			need: runObligation{attempt: new(attempt), completed: completed}, reason: OwedReadFailure, deliveryID: fmt.Sprintf("delivery-%d", attempt),
		}, at); err != nil {
			t.Fatalf("owe attempt %d of run 78: %v", attempt, err)
		}
	}
	owe(1, false, now.Add(-BackfillWindow).Add(time.Minute))
	owe(2, true, now)

	dropped, err := dropOwedReadsBefore(ctx, pool, now.Add(-BackfillWindow).Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(dropped) != 0 || count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`) != 1 {
		t.Fatalf("a drop just past the first owe's expiry dropped %d rows, and run 78's read of attempt 2's completion is owed %d times, want none dropped and 1 owed: the owe of attempt 2 kept attempt 1's age",
			len(dropped), count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`))
	}
	pass()
	if completed, owed := count(t, ctx, pool, edgeCompletedRuns+` and run_attempt = 2`), count(t, ctx, pool, edgeOwedRuns); completed != 1 || owed != 0 {
		t.Errorf("the repair left %d rows of run 78 at attempt 2 ended and %d owed reads, want 1 and 0", completed, owed)
	}
}

// TestAScanCountsTheRowsItAloneRemoved: merged pull request #42 is stored complete, and no read of it
// is owed. Its label then changes to `task`, which takes it out of the population, and no event
// reads it. The next merged-PR search finds #42 labelled `task` and deletes its row, and the tally
// counts that removal (removed), since no event or owed read removed it.
// Negative control: a tally that counts only the rows a scan stores reports nothing for a pass whose
// one correction is the search's deletion.
func TestAScanCountsTheRowsItAloneRemoved(t *testing.T) {
	// Not parallel: it replaces the process's default logger, which the reconcile logs its tallies to (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	recent := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
			node := searchNodeJSON(42, "feat: a widget", "octocat", recent.Format(time.RFC3339), recent.Format(time.RFC3339))
			node["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "task"}}}
			mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
		},
	})
	created := recent.Add(-time.Hour)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 42, Title: "feat: a widget", URL: "https://github.com/acme/widgets/pull/42",
		Author: "octocat", CreatedAt: &created, MergedAt: &recent, MergeCommitSHA: new(fmt.Sprintf("%040x", 4242)),
		Attribution: &AttributionInputs{},
	}); err != nil {
		t.Fatalf("seed #42's complete row: %v", err)
	}
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	if got := count(t, ctx, pool, `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42`); got != 0 {
		t.Fatalf("control: the search that found #42 labelled task left %d rows of it, want none", got)
	}
	tallies := edgeTallies(t, &logged)
	if len(tallies) != 1 {
		t.Fatalf("the pass logged %d tallies of its scans, want 1", len(tallies))
	}
	if group := edgeScan(t, tallies[0], "merged_pull_requests"); group["status"] != "finished" || group["removed"] != float64(1) || group["unknown"] != float64(0) {
		t.Errorf("the merged-PR search's tally = %v, want it finished with 1 row removed and none unknown", group)
	}
}

// TestACompletionNamingNoAttemptRestartsTheOwesExpiry: an attempt of run 78 was owed, still running,
// just under 28 days ago, and run 78 is stored at attempt 2 running, or not stored at all. A read of
// the run's completion is then owed on the same row, naming no attempt, which completes the attempt
// the row owes, attempt 2, or attempt 3 where the row owes attempt 3 and the stored run is behind
// it: a fact the row did not owe, so the row owes that attempt completed and its expiry starts
// again (writeOwedRead), and a drop just past the first owe's expiry keeps the row. Where nothing
// was owed before, the owe of a completion naming no attempt takes the stored attempt 2 and keeps
// its completion (advanceOwedRun).
// Negative controls: a reset that counts a completion only where it names the row's attempt drops
// the row unread; an owe whose stored run's version meets the envelopes' completion before the row
// does binds the completion to attempt 2 and leaves attempt 3 running and old; an advance that
// takes the stored run's completion over the owe's owes attempt 2 still running.
func TestACompletionNamingNoAttemptRestartsTheOwesExpiry(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		stored, owed int64
	}{
		{"with no run stored", 0, 2},
		{"with attempt 2 stored running", 2, 2},
		{"with attempt 2 stored running and attempt 3 owed", 2, 3},
		{"with attempt 2 stored running and nothing owed before", 2, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			now := time.Now()
			if c.stored != 0 {
				started := now.Add(-time.Hour)
				if err := UpsertRun(ctx, pool, DeliveryRun{
					Repo: "acme/widgets", RunID: 78, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", 78), HeadCommitAt: started,
					StartedAt: started, URL: "https://github.com/acme/widgets/actions/runs/78", RunAttempt: new(int(c.stored)),
				}); err != nil {
					t.Fatalf("store attempt %d of run 78 running: %v", c.stored, err)
				}
			}
			type owe struct {
				attempt   *int64
				completed bool
				at        time.Time
			}
			owes := []owe{{nil, true, now}}
			if c.owed != 0 {
				owes = append([]owe{{new(c.owed), false, now.Add(-BackfillWindow).Add(time.Minute)}}, owes...)
			}
			for _, o := range owes {
				if err := writeOwedRead(ctx, pool, owedRead{
					owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 78}, runKind: DeliveryRunKindDeploy,
					need: runObligation{attempt: o.attempt, completed: o.completed}, reason: OwedReadFailure, deliveryID: "delivery-78",
				}, o.at); err != nil {
					t.Fatalf("owe attempt %s of run 78, completed %t: %v", attemptText(o.attempt), o.completed, err)
				}
			}
			want := max(c.owed, c.stored)
			if got := count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = $1`, want); got != 1 {
				t.Fatalf("run 78's read of attempt %d's completion is owed %d times, want 1: the completion naming no attempt was lost", want, got)
			}
			dropped, err := dropOwedReadsBefore(ctx, pool, now.Add(-BackfillWindow).Add(2*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if len(dropped) != 0 {
				t.Errorf("a drop just past the first owe's expiry dropped %d rows, want none: the completion naming no attempt kept attempt %d's age", len(dropped), want)
			}
		})
	}
}

// TestARepairThatStoresAReRunOwesItWithAFreshExpiry: a read of attempt 1 of run 78, completed, was
// owed just under 28 days ago. The reconcile's repair reads run 78 and GitHub answers attempt 2,
// ended, whose event never came; the repair stores attempt 2, but GitHub fails its jobs listing, or
// answers it with a rate limit, which stops the pass before it settles the row. Either way the owe
// then names attempt 2, completed, and its expiry starts again (advanceOwedRun, advanceUnsettled),
// so a drop just past the first owe's expiry keeps it, and the run's listing window, which may
// never reach it again, is not its only way back.
// Negative controls: a repair that keeps the owe as it was leaves attempt 1 with its old age, and
// the drop removes it unread; one that advances it only where it settles the row loses it at the
// rate limit.
func TestARepairThatStoresAReRunOwesItWithAFreshExpiry(t *testing.T) {
	t.Parallel()
	for _, limited := range []bool{false, true} {
		name := "the jobs listing failed"
		if limited {
			name = "the jobs listing rate limited"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			run := &edgeJobsRun{attempt: 2, jobsFailing: !limited, jobsLimited: limited, list: func(attempt int) (int, []any) {
				return 1, []any{edgeJob(edgeReleaseJob, "success", attempt)}
			}}
			fake := edgeJobsGitHub(t, run)
			pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()))
			now := time.Now()
			if err := writeOwedRead(ctx, pool, owedRead{
				owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 78}, runKind: DeliveryRunKindDeploy,
				need: runObligation{attempt: new(int64(1)), completed: true}, reason: OwedReadFailure, deliveryID: "delivery-1",
			}, now.Add(-BackfillWindow).Add(time.Minute)); err != nil {
				t.Fatalf("owe attempt 1 of run 78: %v", err)
			}

			pass()
			if got := count(t, ctx, pool, edgeCompletedRuns+` and run_attempt = 2`); got != 1 {
				t.Fatalf("control: the repair left %d rows of run 78 at attempt 2 ended, want 1", got)
			}
			dropped, err := dropOwedReadsBefore(ctx, pool, now.Add(-BackfillWindow).Add(2*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if owed := count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`); len(dropped) != 0 || owed != 1 {
				t.Errorf("a drop just past the first owe's expiry dropped %d rows, and attempt 2's completion is owed %d times, want none dropped and 1 owed: the repair that stored attempt 2 kept attempt 1's obligation and age", len(dropped), owed)
			}
		})
	}
}

// TestAScanCountsARowAReadInsertedAfterItsCheck: a read of merged pull request #42 begins before the
// reconcile's merged-PR search and holds its claim (mergeRead.claim) uncommitted. The search finds
// #42 labelled `task`, outside the population, and checks its window while no row of #42 is stored.
// The read's row then lands and its claim commits, and the search's delete, which waited behind the
// claim, removes that row. Its transaction decides the removal (deletePullRequestAsRead), so the
// tally counts it, though the window's check, made before the row, saw none.
// Negative control: a removal decided by the window's check counts nothing.
func TestAScanCountsARowAReadInsertedAfterItsCheck(t *testing.T) {
	// Not parallel: it replaces the process's default logger, which the reconcile logs its tallies to (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	recent := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
			node := searchNodeJSON(42, "feat: a widget", "octocat", recent.Format(time.RFC3339), recent.Format(time.RFC3339))
			node["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "task"}}}
			mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
		},
	})
	earlier, err := takeMergeRead(ctx, pool, "acme/widgets", 42)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := earlier.claim(ctx, tx); err != nil {
		t.Fatalf("claim the earlier read of #42: %v", err)
	}
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	}()
	storetest.WaitForLockWaiters(t, tx, 1)
	created := recent.Add(-time.Hour)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 42, Title: "feat: a widget", URL: "https://github.com/acme/widgets/pull/42",
		Author: "octocat", CreatedAt: &created, MergedAt: &recent, MergeCommitSHA: new(fmt.Sprintf("%040x", 4242)),
		Attribution: &AttributionInputs{},
	}); err != nil {
		t.Fatalf("store the earlier read's row of #42: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier read's claim: %v", err)
	}
	testwait.Receive(t, "the pass behind the earlier read's claim", passed)

	if got := count(t, ctx, pool, `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42`); got != 0 {
		t.Fatalf("control: the search that found #42 labelled task left %d rows of it, want none", got)
	}
	tallies := edgeTallies(t, &logged)
	if len(tallies) != 1 {
		t.Fatalf("the pass logged %d tallies of its scans, want 1", len(tallies))
	}
	if group := edgeScan(t, tallies[0], "merged_pull_requests"); group["removed"] != float64(1) {
		t.Errorf("the merged-PR search's tally = %v, want 1 row removed: the removal was decided by the window's check, made before the row landed", group)
	}
}

// TestACancelledRepairThatStoredAReRunStillAdvancesItsOwe: a read of attempt 1 of run 78, completed,
// was owed just under 28 days ago. The reconcile's repair reads run 78 and GitHub answers attempt 2,
// ended; the repair stores attempt 2, but GitHub fails its jobs listing. Another transaction holds
// the owed row, so the repair's settle waits, and the pass is cancelled while it waits. The settle
// fails, and the repair still advances the owe to attempt 2, completed, on a context the pass's end
// does not end (advanceUnsettled), so a drop just past the first owe's expiry keeps it.
// Negative control: a repair that advances only where its settle succeeds leaves attempt 1 with its
// old age, and the drop removes it unread.
func TestACancelledRepairThatStoredAReRunStillAdvancesItsOwe(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 2, jobsFailing: true, list: func(attempt int) (int, []any) {
		return 1, []any{edgeJob(edgeReleaseJob, "success", attempt)}
	}}
	fake := edgeJobsGitHub(t, run)
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	pass, _ := leasedReconciles(t, passCtx, pool, NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()))
	now := time.Now()
	if err := writeOwedRead(ctx, pool, owedRead{
		owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 78}, runKind: DeliveryRunKindDeploy,
		need: runObligation{attempt: new(int64(1)), completed: true}, reason: OwedReadFailure, deliveryID: "delivery-1",
	}, now.Add(-BackfillWindow).Add(time.Minute)); err != nil {
		t.Fatalf("owe attempt 1 of run 78: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select 1 from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 78 for update`); err != nil {
		t.Fatalf("hold run 78's owed row: %v", err)
	}

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		pass()
	}()
	storetest.WaitForLockWaiters(t, tx, 1)
	cancel()
	testwait.Eventually(t, "the cancelled repair's settle to give up its wait for run 78's owed row", func() bool {
		var waiting int
		err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%reads = $7%'`).Scan(&waiting)
		return err == nil && waiting == 0
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("release run 78's owed row: %v", err)
	}
	<-passed

	if got := count(t, ctx, pool, edgeCompletedRuns+` and run_attempt = 2`); got != 1 {
		t.Fatalf("control: the repair left %d rows of run 78 at attempt 2 ended, want 1", got)
	}
	dropped, err := dropOwedReadsBefore(ctx, pool, now.Add(-BackfillWindow).Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if owed := count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`); len(dropped) != 0 || owed != 1 {
		t.Errorf("a drop just past the first owe's expiry dropped %d rows, and attempt 2's completion is owed %d times, want none dropped and 1 owed: the cancelled repair kept attempt 1's obligation and age", len(dropped), owed)
	}
}

// TestARepairAnOweSupersededStillAdvancesItToTheStoredReRun: a read of attempt 1 of run 78,
// completed, was owed just under 28 days ago. The reconcile's repair takes the row's state and its
// read of run 78 is held; meanwhile another delivery of attempt 1 owes the same read again, which
// gives the row a new revision and keeps its age, since no run is stored yet. GitHub then answers
// attempt 2, ended; the repair stores it, its jobs listing fails, and its settle finds the row
// superseded; it still advances the owe to attempt 2, completed, with a fresh expiry, so a drop
// just past the first owe's expiry keeps it.
// Negative control: a settle that advances only a row it held leaves attempt 1 with its old age,
// and the drop removes it unread.
func TestARepairAnOweSupersededStillAdvancesItToTheStoredReRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 2, jobsFailing: true, holdRun: true, held: make(chan struct{}), release: make(chan struct{}),
		list: func(attempt int) (int, []any) {
			return 1, []any{edgeJob(edgeReleaseJob, "success", attempt)}
		}}
	fake := edgeJobsGitHub(t, run)
	// Registered after the fake's own close, so it runs first: a held read never keeps the close waiting.
	releaseHeld := sync.OnceFunc(func() { close(run.release) })
	t.Cleanup(releaseHeld)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()))
	now := time.Now()
	owe := func(delivery string, at time.Time) {
		t.Helper()
		if err := writeOwedRead(ctx, pool, owedRead{
			owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 78}, runKind: DeliveryRunKindDeploy,
			need: runObligation{attempt: new(int64(1)), completed: true}, reason: OwedReadFailure, deliveryID: delivery,
		}, at); err != nil {
			t.Fatalf("owe attempt 1 of run 78 for %s: %v", delivery, err)
		}
	}
	owe("delivery-1", now.Add(-BackfillWindow).Add(time.Minute))

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		pass()
	}()
	select {
	case <-run.held:
	case <-passed:
		t.Fatal("control: the repair's pass ended without reading run 78")
	}
	owe("delivery-2", now)
	releaseHeld()
	<-passed

	if got := count(t, ctx, pool, edgeCompletedRuns+` and run_attempt = 2`); got != 1 {
		t.Fatalf("control: the repair left %d rows of run 78 at attempt 2 ended, want 1", got)
	}
	dropped, err := dropOwedReadsBefore(ctx, pool, now.Add(-BackfillWindow).Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if owed := count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`); len(dropped) != 0 || owed != 1 {
		t.Errorf("a drop just past the first owe's expiry dropped %d rows, and attempt 2's completion is owed %d times, want none dropped and 1 owed: the repair whose settle found the row superseded kept attempt 1's obligation and age", len(dropped), owed)
	}
}

// TestAFinishedIntakeReadAdvancesTheOweThatSupersededIt: a read of attempt 1 of run 78, completed,
// was owed just under 28 days ago. A `completed` delivery of attempt 1 is read, and its read of the
// run is held; meanwhile another delivery of attempt 1 owes the same read again, which gives the row
// a new revision and keeps its age, since no run is stored yet. The read then gets attempt 2, ended,
// stores it and its whole listing, and finishes, but its delete finds the row superseded; it
// advances the owe to attempt 2, completed, at the intake's clock, so a drop just past the first
// owe's expiry keeps it.
// Negative control: a finished read whose settle advances at the zero time leaves the owe dated
// 0001-01-01, and the drop removes it.
func TestAFinishedIntakeReadAdvancesTheOweThatSupersededIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 2, holdRun: true, held: make(chan struct{}), release: make(chan struct{}),
		list: func(attempt int) (int, []any) {
			return 1, []any{edgeJob(edgeReleaseJob, "success", attempt)}
		}}
	fake := edgeJobsGitHub(t, run)
	// Registered after the fake's own close, so it runs first: a held read never keeps the close waiting.
	releaseHeld := sync.OnceFunc(func() { close(run.release) })
	t.Cleanup(releaseHeld)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	now := time.Now()
	owe := func(delivery string, at time.Time) {
		t.Helper()
		if err := writeOwedRead(ctx, pool, owedRead{
			owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 78}, runKind: DeliveryRunKindDeploy,
			need: runObligation{attempt: new(int64(1)), completed: true}, reason: OwedReadFailure, deliveryID: delivery,
		}, at); err != nil {
			t.Fatalf("owe attempt 1 of run 78 for %s: %v", delivery, err)
		}
	}
	owe("delivery-1", now.Add(-BackfillWindow).Add(time.Minute))

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"),
		"delivery-a", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	testwait.Receive(t, "the intake's read of run 78", run.held)
	owe("delivery-2", now)
	releaseHeld()
	awaitAcknowledged(t, natsClient)

	if succeeded := count(t, ctx, pool, edgeJobAs, edgeReleaseJob, "success"); succeeded != 1 {
		t.Fatalf("control: the intake's read left %d successful production jobs of run 78, want 1", succeeded)
	}
	dropped, err := dropOwedReadsBefore(ctx, pool, now.Add(-BackfillWindow).Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if owed := count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`); len(dropped) != 0 || owed != 1 {
		t.Errorf("a drop just past the first owe's expiry dropped %d rows, and attempt 2's completion is owed %d times, want none dropped and 1 owed: the finished read did not advance the row that superseded it, or dated it wrongly", len(dropped), owed)
	}
}

// TestAnIntakeReadThatStoredAReRunOwesIt: a read of attempt 1 of run 78, completed, was owed just
// under 28 days ago. A `completed` delivery of attempt 1 is read while GitHub answers attempt 2,
// ended, and fails its jobs listing. The read stores attempt 2 and owes the read again, and the owe
// names what it stored, attempt 2 completed, in the same transaction (writeOwedRead), so its expiry
// starts again and a drop just past the first owe's expiry keeps it.
// Negative control: an owe that names only the envelopes' attempt leaves attempt 1 with its old
// age, and the drop removes it unread.
func TestAnIntakeReadThatStoredAReRunOwesIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeJobsRun{attempt: 2, jobsFailing: true, list: func(attempt int) (int, []any) {
		return 1, []any{edgeJob(edgeReleaseJob, "success", attempt)}
	}}
	fake := edgeJobsGitHub(t, run)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	now := time.Now()
	if err := writeOwedRead(ctx, pool, owedRead{
		owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 78}, runKind: DeliveryRunKindDeploy,
		need: runObligation{attempt: new(int64(1)), completed: true}, reason: OwedReadFailure, deliveryID: "delivery-1",
	}, now.Add(-BackfillWindow).Add(time.Minute)); err != nil {
		t.Fatalf("owe attempt 1 of run 78: %v", err)
	}

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"),
		"delivery-a", edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	awaitAcknowledged(t, natsClient)

	if got := count(t, ctx, pool, edgeCompletedRuns+` and run_attempt = 2`); got != 1 {
		t.Fatalf("control: the intake's read left %d rows of run 78 at attempt 2 ended, want 1", got)
	}
	dropped, err := dropOwedReadsBefore(ctx, pool, now.Add(-BackfillWindow).Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if owed := count(t, ctx, pool, edgeOwedCompleted+` and run_attempt = 2`); len(dropped) != 0 || owed != 1 {
		t.Errorf("a drop just past the first owe's expiry dropped %d rows, and attempt 2's completion is owed %d times, want none dropped and 1 owed: the intake's owe kept attempt 1's obligation and age", len(dropped), owed)
	}
}
