package delivery

// The edges of the owed reads (reads_owed.go) and of the scans' tallies (scanRecoveries) that a
// replay, a late event, an earlier attempt, a database away and a scan that failed reach. Every
// case reads only the intake's and the reconcile's effects: its rows, its acknowledgements and its
// log lines.

import (
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// edgeRun is what edgeRunGitHub's GitHub answers of deploy run 78 of acme/widgets when asked: a 500
// while failing, and otherwise its attempt, completed and successful or still in progress.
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
		mustEncode(t, w, answer)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/78/jobs", func(w http.ResponseWriter, _ *http.Request) {
		attempt, _, _ := read()
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []any{map[string]any{
			"name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success", "run_attempt": attempt,
			"started_at": started, "completed_at": finished,
		}}})
	})
	answerGitHub(t, fake, nil)
	return fake
}

// edgeRunEnvelope is the envelope of run 78 of the deploy workflow at path for action, naming
// attempt.
func edgeRunEnvelope(path, action string, attempt int) map[string]string {
	return map[string]string{"kind": "workflow", "action": action, "repo": "acme/widgets", "path": path, "run_id": "78", "run_attempt": fmt.Sprint(attempt)}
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
// then lands, and its read writes nothing, since a read that began after it took over the pull
// request's write (takeMergeRead): #42 keeps the newer read's row, nothing stays owed, and no read
// of #42 is left running. The late read is the reconcile's repair, with the `labeled` delivery's
// read the newer one, and the other way round.
// Negative control: a read that writes whichever read began later deletes the row the newer read
// stored.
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
			if got := count(t, ctx, pool, owedMerge); got != 0 {
				t.Errorf("#42's read is owed %d times once the %s's late answer landed, want none: the newer read finished it", got, late)
			}
		})
	}
}

// TestALatePartialCompletionLeavesTheNewerReadsRowStored: merged pull request #42 has a partial
// row, as the merged-PR search writes one, and the reconcile's completion of it reads #42 while
// GitHub names it "feat: a widget". That answer reaches the completion only after #42 was renamed
// "feat: a renamed widget" and a `closed` delivery's read stored its complete row under that title.
// The completion's late answer then writes nothing, since the intake's read began after it took its
// generation (takeMergeRead): #42 keeps the newer read's title, and no read of #42 is left running.
// Negative control: a completion that writes whichever read began later stores the old title over
// the newer read's row, which a complete row's upsert allows.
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
