package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestDeliveryChecksAnOwedEnvelopeOfAnOlderListenerKeepsTheStoredTimes: the release before's
// listing stored a PR-checks run completed, with GitHub's created_at and head commit time and no
// order. A completed envelope of that attempt from a listener older than the relay of PR-checks
// runs names neither time. Replayed at the same completion, its write takes the row (an equal
// completion over a row with no order) and keeps the two stored times, rather than writing the
// attempt's run_started_at over them.
func TestDeliveryChecksAnOwedEnvelopeOfAnOlderListenerKeepsTheStoredTimes(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const id = 7601
	created := checksStart.Add(-time.Hour)
	started, done := created.Add(2*time.Minute), created.Add(9*time.Minute)
	headCommit := created.Add(-time.Minute)
	rig.putChecksRun(id, 1, created, started, &done)
	answer := rig.github.answerOf(id)
	if err := UpsertRun(rig.ctx, rig.pool, StoredRun(rig.settings.DeployRepo, DeliveryRunKindPRChecks, fetchedOf(t, answer))); err != nil {
		t.Fatalf("store run %d completed as the release before's listing did: %v", id, err)
	}
	in := &Intake{pool: rig.pool, github: rig.github.client, heldDurable: heldDurable{tuning: tuningFor(t), clock: clock.Real()}}
	for i, payload := range listenerPayloads(t, checksDeliveryBody(t, answer, "completed")) {
		if payload["created_at"] == "" || payload["head_commit_at"] == "" {
			t.Fatalf("this listener's envelope of run %d names created_at %q and head_commit_at %q, want both, or dropping them proves nothing",
				id, payload["created_at"], payload["head_commit_at"])
		}
		delete(payload, "created_at")
		delete(payload, "head_commit_at")
		if _, err := in.routeWorkflowEnvelope(withDeliveryID(rig.ctx, fmt.Sprintf("older-listener-%d-%d", id, i)), &rig.settings, payload); err != nil {
			t.Fatalf("route the older listener's completed envelope of run %d: %v", id, err)
		}
	}
	if status, _ := storedRunOrder(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id); status == nil || *status != "completed" {
		t.Fatalf("after the older listener's envelope run %d holds the order %s, want completed: the envelope's write must take the row, or the kept times prove nothing",
			id, describeStatus(status))
	}
	stored, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id)
	if !found || stored.run.CreatedAt == nil || !stored.run.CreatedAt.Equal(created) || !stored.run.HeadCommitAt.Equal(headCommit) {
		t.Fatalf("after the older listener's envelope run %d holds created_at %s and head_commit_at %s (found %v), want %s and %s as stored",
			id, describeMoment(stored.run.CreatedAt), describeMoment(&stored.run.HeadCommitAt), found, describeMoment(&created), describeMoment(&headCommit))
	}
}

// TestDeliveryChecksAnUnknownAttemptKeepsAKnownOneAndALegacyCompletionComparesByItsEnd: an ordered
// write that names no attempt never replaces a row whose attempt is known, and over a completion an
// earlier release stored, with no order columns, an ordered completion earlier than the stored one
// changes nothing.
func TestDeliveryChecksAnUnknownAttemptKeepsAKnownOneAndALegacyCompletionComparesByItsEnd(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	at := func(minute int) time.Time { return time.Date(2026, 12, 24, 14, minute, 0, 0, time.UTC) }
	run := func(id int64, attempt *int, completed *time.Time) DeliveryRun {
		stored := DeliveryRun{Repo: deliveryRepo, RunID: id, Kind: DeliveryRunKindPRChecks, HeadSHA: fmt.Sprintf("%040x", id),
			HeadCommitAt: at(0), StartedAt: at(1), CreatedAt: new(at(1)), URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", deliveryRepo, id),
			RunAttempt: attempt, CompletedAt: completed}
		if completed != nil {
			stored.Conclusion = new(DeliveryRunConclusionSuccess)
		}
		return stored
	}
	read := func(id int64) DeliveryRun {
		t.Helper()
		stored, found := readStoredRun(t, ctx, pool, deliveryRepo, id)
		if !found {
			t.Fatalf("run %d is not stored", id)
		}
		return stored.run
	}
	if _, err := upsertCheckRun(ctx, pool, run(1, new(2), nil), "in_progress", at(10)); err != nil {
		t.Fatalf("store attempt 2 of run 1 running: %v", err)
	}
	if _, err := upsertCheckRun(ctx, pool, run(1, nil, new(at(20))), "completed", at(20)); err != nil {
		t.Fatalf("write run 1 completed with no attempt: %v", err)
	}
	if got := read(1); got.RunAttempt == nil || *got.RunAttempt != 2 || got.CompletedAt != nil {
		t.Fatalf("after a write that names no attempt run 1 is %+v; want attempt 2 still running", got)
	}
	if err := UpsertRun(ctx, pool, run(2, nil, new(at(30)))); err != nil {
		t.Fatalf("store run 2 completed as an earlier release did: %v", err)
	}
	if _, err := upsertCheckRun(ctx, pool, run(2, nil, new(at(25))), "completed", at(25)); err != nil {
		t.Fatalf("write an earlier completion of run 2: %v", err)
	}
	if got := read(2); got.CompletedAt == nil || !got.CompletedAt.Equal(at(30)) {
		t.Fatalf("after an earlier completion run 2 is %+v; want its stored completion at %s kept", got, describeMoment(new(at(30))))
	}
}

// TestDeliveryChecksHistoryReadsNothingOfASupersededListing: a history window's listing older than
// the stored row reads no jobs and fails no window. The stored row is the completed attempt 2, and
// a listing of the run that names no attempt, or names attempt 1, certifies nothing about it: the
// range moves past the window, and the row stays as it was.
func TestDeliveryChecksHistoryReadsNothingOfASupersededListing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		attempt int
	}{
		{name: "a listing that names no attempt", attempt: 0},
		{name: "a listing of attempt 1", attempt: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			const runID = 1101
			stored := runningCheckRun(runID, 2, "2024-01-01T02:20:00Z")
			stored.CompletedAt, stored.Conclusion = ptrTime("2024-01-01T02:30:00Z"), new(DeliveryRunConclusionSuccess)
			if _, err := upsertCheckRun(ctx, pool, stored, "completed", *stored.CompletedAt); err != nil {
				t.Fatalf("store the completed attempt 2: %v", err)
			}
			github := newStoredJobsGitHub(t)
			github.list(listedRun(runID, row.attempt, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
			reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
			since := *ptrTime(storedJobsCreated)
			until := since.Add(time.Hour)
			clearQueuedCheckHistory(t, pool)
			queueCheckHistory(t, pool, since, until, since)

			if err := reconcile.backfillChecksRuns(ctx, "acme", "widgets", settings, until); err != nil {
				t.Fatalf("import the window: %v", err)
			}
			if got := github.requestsOf(runID); got != 0 {
				t.Fatalf("the import read run %d's jobs %d times, want none: the listing is older than the stored attempt 2", runID, got)
			}
			if _, _, through, _ := checkHistoryBounds(t, pool); !through.Equal(until) {
				t.Fatalf("the window is through %s, want %s: a superseded listing fails no window", describeMoment(&through), describeMoment(&until))
			}
			run, found := readStoredRun(t, ctx, pool, deliveryRepo, runID)
			if !found || run.run.RunAttempt == nil || *run.run.RunAttempt != 2 || run.run.CompletedAt == nil || !run.run.CompletedAt.Equal(*stored.CompletedAt) {
				t.Fatalf("after the import run %d is %+v (found %v), want the completed attempt 2 kept", runID, run.run, found)
			}
		})
	}
}

// TestDeliveryChecksACompletedRunWithNoJobsLeavesNothingOwedOrDue: a completed attempt GitHub
// created no jobs for (startup_failure, action_required) has a whole listing of no jobs, which
// stores nothing and is no failure. The intake reads only that listing and returns no error, so the
// envelope is not owed; the history import moves its window past the run.
func TestDeliveryChecksACompletedRunWithNoJobsLeavesNothingOwedOrDue(t *testing.T) {
	t.Parallel()
	t.Run("the intake", func(t *testing.T) {
		t.Parallel()
		rig := newChecksRig(t)
		const id = 7501
		created := checksStart.Add(-time.Hour)
		done := created.Add(time.Minute)
		run, _ := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, id, 1, created, created, &done)
		run["conclusion"] = "startup_failure"
		rig.github.put(id, run, []map[string]any{})
		requireAsked(t, "the intake's handling of the completed envelope of a run with no jobs", rig.relayEnvelope(id, 1, "completed"),
			fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/1/jobs", rig.settings.DeployRepo, id))
		stored, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id)
		if !found || stored.run.CompletedAt == nil || len(stored.jobs) != 0 || stored.proof != nil {
			t.Fatalf("run %d is stored as %+v (found %v) with jobs %+v and the proof of attempt %s, want it completed with no job and no proof",
				id, stored.run, found, stored.jobs, describeCount(stored.proof))
		}
	})
	t.Run("the history import", func(t *testing.T) {
		t.Parallel()
		const runID = 1105
		pool, ctx := deliveryTestPool(t)
		settings := seedDeliverySettings(t, ctx, pool)
		github := newStoredJobsGitHub(t)
		github.list(listedRun(runID, 1, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
		github.answerJobs(runID)
		since := *ptrTime(storedJobsCreated)
		until := since.Add(time.Hour)
		clearQueuedCheckHistory(t, pool)
		queueCheckHistory(t, pool, since, until, since)
		reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
		if err := reconcile.backfillChecksRuns(ctx, "acme", "widgets", settings, until); err != nil {
			t.Fatalf("import the window: %v", err)
		}
		if got := github.requestsOf(runID); got != 1 {
			t.Fatalf("the import read run %d's jobs %d times, want once", runID, got)
		}
		if _, _, through, _ := checkHistoryBounds(t, pool); !through.Equal(until) {
			t.Fatalf("the window is through %s, want %s: a listing of no jobs fails no window", describeMoment(&through), describeMoment(&until))
		}
		if jobs, err := ListRunJobs(ctx, pool, deliveryRepo, runID); err != nil || len(jobs) != 0 {
			t.Fatalf("a listing of no jobs stored the jobs %+v (%v), want none", jobs, err)
		}
	})
}

// TestDeliveryRelayedChecksAHistoryListingReadsTheAttemptItListsAgain: the intake stored a PR-checks
// run from attempt 1's completed envelope, with attempt 1's jobs and proof. A window of the history
// import then lists the run at attempt 1, completed, as the relay stored it (storeListedCheckRun).
// The listing is not newer than the ordered row, as it names the same attempt, completed, at the
// same updated_at (checkRunNewer), so its run write changes nothing; the row holds that attempt
// completed, so the import reads the jobs of the attempt its listing names (/attempts/1/jobs),
// never the latest attempt's. Where GitHub has run attempt 2 since the listing, with a failed job,
// that read answers attempt 1's own job, and the import's write leaves attempt 1's job row. Where
// GitHub's answer counts one job more than it lists, or lists one job twice, it is partial: the
// import writes none of it and returns an error, so the window stays due. In each row the run keeps
// its stored completion, job row and proof.
func TestDeliveryRelayedChecksAHistoryListingReadsTheAttemptItListsAgain(t *testing.T) {
	t.Parallel()
	const id = 9986
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rerunStart, rerunDone := done.Add(10*time.Minute), done.Add(15*time.Minute)
	lint := map[string]any{
		"id": id*10 + 9, "name": "lint", "run_attempt": 1, "head_sha": fmt.Sprintf("%040x", id), "status": "completed", "conclusion": "success",
		"started_at": formatWindowBound(created), "completed_at": formatWindowBound(done), "steps": []any{},
	}
	for _, row := range []struct {
		name    string
		answer  func(rig *checksRig, first []map[string]any)
		partial bool
	}{
		{
			name: "GitHub has run attempt 2 since the listing",
			answer: func(rig *checksRig, first []map[string]any) {
				rerun, rerunJobs := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, id, 2, created, rerunStart, &rerunDone)
				rerunJobs[0]["conclusion"] = "failure"
				rig.github.put(id, rerun, rerunJobs)
				rig.github.putAttemptJobs(id, 1, first)
			},
		},
		{
			name: "a jobs answer that counts one job more than it lists", partial: true,
			answer: func(rig *checksRig, _ []map[string]any) {
				rig.github.put(id, rig.github.answerOf(id), []map[string]any{lint})
				rig.github.countJobsMore(1)
			},
		},
		{
			name: "a jobs answer that lists one job twice", partial: true,
			answer: func(rig *checksRig, _ []map[string]any) {
				rig.github.put(id, rig.github.answerOf(id), []map[string]any{lint, lint})
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			repo := rig.settings.DeployRepo
			listing, first := checksRunAnswer(repo, rig.settings.PRChecksWorkflowPath, id, 1, created, created, &done)
			rig.github.put(id, listing, first)
			rig.relayCompletion(id, 1)
			rig.requireCompleted(id, 1, done)

			row.answer(rig, first)
			owner, name := rig.ownerAndName()
			err := rig.reconcile.storeListedCheckRun(rig.ctx, owner, name, repo, rig.settings.Production(), fetchedOf(t, listing), nil)
			asked := rig.github.take()
			rig.requireCompleted(id, 1, done)
			requireAsked(t, "the history listing's write where "+row.name, asked, fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/1/jobs", repo, id))
			switch {
			case row.partial && err == nil:
				t.Fatalf("the history listing's write of run %d where %s returned no error, want the partial read reported, so the window stays due", id, row.name)
			case !row.partial && err != nil:
				t.Fatalf("the history listing's write of run %d where %s: %v", id, row.name, err)
			}
		})
	}
}
