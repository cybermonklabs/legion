//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestTaskFailedReviewWhileProducerIsClosedSurvivesRelease(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			consumer := map[string]any{"id": "consumer", "role": "joiner", "needs": []string{"join"}, "merges": false}
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("first-review"), apitest.ReviewOfJoin("owed-review"), consumer)
			producer := f.Take(t, "join", f.Team)
			joiner := f.Worker(t, "session-joiner")
			joinerBinding := f.ConfirmAt(t, producer, joiner, apitest.TaskWorkflowHead)
			accepted := f.ReportFor(t, producer, joinerBinding, joiner,
				report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
			first, owed := f.Take(t, "first-review", f.Team), f.Take(t, "owed-review", f.Team)
			firstWorker, owedWorker := f.Worker(t, "session-first-reviewer"), f.Worker(t, "session-owed-reviewer")
			firstBinding, owedBinding := f.ConfirmAt(t, first, firstWorker, apitest.TaskWorkflowHead), f.ConfirmAt(t, owed, owedWorker, apitest.TaskWorkflowHead)
			var closed workflowstore.TaskRelease
			var roundID string
			if tc.closeFirst {
				closed = testserver.CloseReportedTask(t, f, "join", producer)
				stopped := f.Workflow(t)
				if held := apitest.TaskAttemptIn(t, stopped, producer); !held.PassStands || held.Current || !apitest.TaskSlotIn(t, stopped, "consumer").Ready {
					t.Fatalf("a stop alone must preserve the unfailed report: %+v", held)
				}
			}
			failure := f.ReportReview(t, first, firstBinding, firstWorker, "fail")
			if !tc.closeFirst {
				beforeClose := f.Workflow(t)
				if len(beforeClose.FailureRounds) != 1 {
					t.Fatalf("the first failure did not open an owed round before stop: %+v", beforeClose.FailureRounds)
				}
				roundID = beforeClose.FailureRounds[0].ID
				closed = testserver.CloseReportedTask(t, f, "join", producer)
			}

			after := f.Workflow(t)
			if len(after.FailureRounds) != 1 || !slices.Equal(after.FailureRounds[0].Failed, []string{producer}) ||
				len(after.FailureRounds[0].Members) != 2 || !slices.Contains(after.FailureRounds[0].Members, first) ||
				!slices.Contains(after.FailureRounds[0].Members, owed) || !slices.Equal(after.FailureRounds[0].Reports, []string{failure.ID}) ||
				(roundID != "" && after.FailureRounds[0].ID != roundID) {
				t.Errorf("failure %s on stopped attempt %s must retain the exact owed reviewer %s: %+v", failure.ID, producer, owed, after.FailureRounds)
			}
			assertBlocked := func(snapshot workflowstore.TaskWorkflow) {
				t.Helper()
				held := apitest.TaskAttemptIn(t, snapshot, producer)
				slot := apitest.TaskSlotIn(t, snapshot, "join")
				if held.PassStands || held.Current || held.Report == nil || held.Report.ID != accepted.ID || held.Report.Verdict != "pass" ||
					slot.Attempt != producer || slot.ClosedAt == nil || slot.LaunchReady || apitest.TaskSlotIn(t, snapshot, "consumer").Ready {
					t.Errorf("the failed report still supplies work or the stop changed its accepted receipt: attempt=%+v slot=%+v", held, slot)
				}
				firstSlot := apitest.TaskSlotIn(t, snapshot, "first-review")
				if response := f.Call(t, http.MethodPost, "/tasks/first-review/take", f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), firstSlot.ReadinessRevision)); response.Code != http.StatusConflict {
					t.Errorf("take on known-failed work returned %d, want 409: %s", response.Code, response.Body.String())
				}
			}
			assertBlocked(after)
			apitest.WantStatus(t, "a stopped launch must not reactivate",
				f.Call(t, http.MethodGet, "/runs/"+producer+"/launches/1?task=join", joiner, nil), http.StatusConflict)
			release := func() workflowstore.TaskSlot {
				t.Helper()
				ended := slices.Clone(closed.Launches)
				ended[0].BindingID = joinerBinding
				wrongLaunch := slices.Clone(ended)
				wrongLaunch[0].Number = 2
				apitest.WantStatus(t, "release requires the exact stopped launch proof",
					f.Call(t, http.MethodPost, "/tasks/join/release/open", f.Daemon, map[string]any{
						"team_run": f.Team, "release_id": closed.ReleaseID, "ended": wrongLaunch,
					}), http.StatusConflict)
				apitest.WantStatus(t, "the close census echo is no proof that the launch ended",
					f.Call(t, http.MethodPost, "/tasks/join/release/open", f.Daemon, map[string]any{
						"team_run": f.Team, "release_id": closed.ReleaseID, "ended": closed.Launches,
					}), http.StatusConflict)
				apitest.WantStatus(t, "release after proving the exact stopped launch ended",
					f.Call(t, http.MethodPost, "/tasks/join/release/open", f.Daemon, map[string]any{
						"team_run": f.Team, "release_id": closed.ReleaseID, "ended": ended,
					}), http.StatusOK)
				opened := apitest.TaskSlotIn(t, f.Workflow(t), "join")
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
				apitest.WantStatus(t, "release alone does not bypass the owed reviewer",
					f.Call(t, http.MethodPost, "/tasks/join/take", f.Daemon, apitest.TakeTaskBody(newTeam, uuid.NewString(), opened.ReadinessRevision)), http.StatusConflict)
			}
			second := f.ReportReview(t, owed, owedBinding, owedWorker, "fail")
			settled := f.Workflow(t)
			if len(settled.FailureRounds) != 0 {
				t.Errorf("the last owed report did not finish the round: %+v", settled.FailureRounds)
			}
			if tc.openWhileOwed {
				if unheld := apitest.TaskSlotIn(t, settled, "join"); !unheld.Ready || unheld.ReadinessRevision <= heldRevision {
					t.Fatalf("the last owed report did not advance the released task's readiness: %+v, held revision=%d", unheld, heldRevision)
				}
				apitest.WantStatus(t, "the held revision cannot take after the round ends",
					f.Call(t, http.MethodPost, "/tasks/join/take", f.Daemon, apitest.TakeTaskBody(newTeam, uuid.NewString(), heldRevision)), http.StatusConflict)
			} else {
				assertBlocked(settled)
				release()
			}
			fix := f.Take(t, "join", newTeam)
			next := apitest.TaskAttemptIn(t, f.Workflow(t), fix)
			wantFindings := []string{failure.ID, second.ID}
			slices.Sort(wantFindings)
			slices.Sort(next.Findings)
			if next.ID == producer || next.Previous != producer || next.TeamRun != newTeam || !slices.Equal(next.Findings, wantFindings) {
				t.Fatalf("new fix did not get the exact stopped attempt's findings: %+v, want %v", next, wantFindings)
			}
			apitest.WantStatus(t, "the old launch still cannot receive work after the new take",
				f.Call(t, http.MethodGet, "/runs/"+producer+"/launches/1?task=join", joiner, nil), http.StatusConflict)
		})
	}
}
