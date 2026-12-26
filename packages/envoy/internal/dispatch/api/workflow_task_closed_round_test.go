package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskFailedReviewWhileProducerIsClosedSurvivesRelease(t *testing.T) {
	for _, tc := range []struct {
		name          string
		closeFirst    bool
		openWhileOwed bool
	}{
		{name: "failure after the producer stops", closeFirst: true},
		{name: "producer stops during the round"},
		{name: "ended launch releases before owed reviewer reports", openWhileOwed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			consumer := map[string]any{"id": "consumer", "role": "joiner", "needs": []string{"join"}, "merges": false}
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("first-review"), reviewOfJoin("owed-review"), consumer)
			producer := f.take(t, "join", f.team)
			joiner := f.worker(t, "session-joiner")
			producerBinding := f.confirmAt(t, producer, joiner, taskWorkflowHead)
			accepted := f.reportFor(t, producer, producerBinding, joiner,
				report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
			first, owed := f.take(t, "first-review", f.team), f.take(t, "owed-review", f.team)
			firstWorker, owedWorker := f.worker(t, "session-first-reviewer"), f.worker(t, "session-owed-reviewer")
			firstBinding, owedBinding := f.confirmAt(t, first, firstWorker, taskWorkflowHead), f.confirmAt(t, owed, owedWorker, taskWorkflowHead)
			var closed workflowstore.TaskRelease
			var roundID string
			if tc.closeFirst {
				closed = closeReportedTask(t, f, "join", producer)
				stopped := f.workflow(t)
				if held := taskAttemptIn(t, stopped, producer); !held.PassStands || held.Current || !taskSlotIn(t, stopped, "consumer").Ready {
					t.Fatalf("a stop alone must preserve the unfailed report: %+v", held)
				}
			}
			failure := f.reportReview(t, first, firstBinding, firstWorker, "fail")
			if !tc.closeFirst {
				beforeClose := f.workflow(t)
				if len(beforeClose.FailureRounds) != 1 {
					t.Fatalf("the first failure did not open an owed round before stop: %+v", beforeClose.FailureRounds)
				}
				roundID = beforeClose.FailureRounds[0].ID
				closed = closeReportedTask(t, f, "join", producer)
			}

			after := f.workflow(t)
			if len(after.FailureRounds) != 1 || !slices.Equal(after.FailureRounds[0].Failed, []string{producer}) ||
				len(after.FailureRounds[0].Members) != 2 || !slices.Contains(after.FailureRounds[0].Members, first) ||
				!slices.Contains(after.FailureRounds[0].Members, owed) || !slices.Equal(after.FailureRounds[0].Reports, []string{failure.ID}) ||
				(roundID != "" && after.FailureRounds[0].ID != roundID) {
				t.Errorf("failure %s on stopped attempt %s must retain the exact owed reviewer %s: %+v", failure.ID, producer, owed, after.FailureRounds)
			}
			assertBlocked := func(snapshot workflowstore.TaskWorkflow) {
				t.Helper()
				held := taskAttemptIn(t, snapshot, producer)
				slot := taskSlotIn(t, snapshot, "join")
				if held.PassStands || held.Current || held.Report == nil || held.Report.ID != accepted.ID || held.Report.Verdict != "pass" ||
					slot.Attempt != producer || slot.ClosedAt == nil || slot.LaunchReady || taskSlotIn(t, snapshot, "consumer").Ready {
					t.Errorf("the failed report still supplies work or the stop changed its accepted receipt: attempt=%+v slot=%+v", held, slot)
				}
				firstSlot := taskSlotIn(t, snapshot, "first-review")
				if response := f.call(t, http.MethodPost, "/tasks/first-review/take", f.daemon, takeTaskBody(f.team, uuid.NewString(), firstSlot.ReadinessRevision)); response.Code != http.StatusConflict {
					t.Errorf("take on known-failed work returned %d, want 409: %s", response.Code, response.Body.String())
				}
			}
			assertBlocked(after)
			wantStatus(t, "a stopped launch must not reactivate",
				f.call(t, http.MethodGet, "/runs/"+producer+"/launches/1?task=join", joiner, nil), http.StatusConflict)
			release := func() workflowstore.TaskSlot {
				t.Helper()
				wantStatus(t, "release requires the exact stopped launch proof",
					f.call(t, http.MethodPost, "/tasks/join/release/open", f.daemon, map[string]any{
						"team_run": f.team, "release_id": closed.ReleaseID, "ended": []workflowstore.LaunchEnd{{Attempt: producer, Number: 2}},
					}), http.StatusConflict)
				open := map[string]any{"team_run": f.team, "release_id": closed.ReleaseID, "ended": closed.Launches}
				wantStatus(t, "the close response alone does not prove its process ended",
					f.call(t, http.MethodPost, "/tasks/join/release/open", f.daemon, open), http.StatusConflict)
				wantStatus(t, "record the exact stopped producer's process end",
					f.call(t, http.MethodPut, "/runs/"+producer+"/launches/1/execution", f.daemon, report.LaunchExecution{
						TeamRun: f.team, BindingID: producerBinding, EndedAt: closed.ClosedAt,
					}), http.StatusOK)
				wantStatus(t, "release after proving the exact stopped launch ended",
					f.call(t, http.MethodPost, "/tasks/join/release/open", f.daemon, open), http.StatusOK)
				opened := taskSlotIn(t, f.workflow(t), "join")
				if opened.Attempt != "" || opened.ClosedAt != nil {
					t.Fatalf("release restarted work without a take: %+v", opened)
				}
				return opened
			}
			newTeam := uuid.NewString()
			var heldRevision int64
			if tc.openWhileOwed {
				opened := release()
				heldRevision = opened.ReadinessRevision
				wantStatus(t, "release alone does not bypass the owed reviewer",
					f.call(t, http.MethodPost, "/tasks/join/take", f.daemon, takeTaskBody(newTeam, uuid.NewString(), opened.ReadinessRevision)), http.StatusConflict)
			}
			second := f.reportReview(t, owed, owedBinding, owedWorker, "fail")
			settled := f.workflow(t)
			if len(settled.FailureRounds) != 0 {
				t.Errorf("the last owed report did not finish the round: %+v", settled.FailureRounds)
			}
			if tc.openWhileOwed {
				if unheld := taskSlotIn(t, settled, "join"); !unheld.Ready || unheld.ReadinessRevision <= heldRevision {
					t.Fatalf("the last owed report did not advance the released task's readiness: %+v, held revision=%d", unheld, heldRevision)
				}
				wantStatus(t, "the held revision cannot take after the round ends",
					f.call(t, http.MethodPost, "/tasks/join/take", f.daemon, takeTaskBody(newTeam, uuid.NewString(), heldRevision)), http.StatusConflict)
			} else {
				assertBlocked(settled)
				release()
			}
			fix := f.take(t, "join", newTeam)
			next := taskAttemptIn(t, f.workflow(t), fix)
			wantFindings := []string{failure.ID, second.ID}
			slices.Sort(wantFindings)
			slices.Sort(next.Findings)
			if next.ID == producer || next.Previous != producer || next.TeamRun != newTeam || !slices.Equal(next.Findings, wantFindings) {
				t.Fatalf("new fix did not get the exact stopped attempt's findings: %+v, want %v", next, wantFindings)
			}
			wantStatus(t, "the old launch still cannot receive work after the new take",
				f.call(t, http.MethodGet, "/runs/"+producer+"/launches/1?task=join", joiner, nil), http.StatusConflict)
		})
	}
}
