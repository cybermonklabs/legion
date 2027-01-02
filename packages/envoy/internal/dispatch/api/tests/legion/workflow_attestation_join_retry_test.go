//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestJoinedCheckUsesTheStandingInputAfterCIFix(t *testing.T) {
	const rightHead = "2222222222222222222222222222222222222222"
	const joinedHead = "3333333333333333333333333333333333333333"
	const changedHead = "4444444444444444444444444444444444444444"
	for _, role := range []string{"reviewer", "tester"} {
		for _, tc := range []struct {
			name, fixHead string
		}{
			{name: "no CI failure"},
			{name: "unchanged fix", fixHead: apitest.TaskWorkflowHead},
			{name: "changed fix", fixHead: changedHead},
		} {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				f := testserver.NewTaskSettlementFixture(t)
				f.SetPlan(t,
					map[string]any{"id": "left", "role": "implementer", "merges": false},
					map[string]any{"id": "right", "role": "implementer", "merges": false},
					map[string]any{"id": "join", "role": "joiner", "needs": []string{"left", "right"}, "merges": true},
					map[string]any{"id": "check", "role": role, "attests": []string{"left", "right", "join"}})

				finish := func(attempt, session, revision string, pull bool) report.Receipt {
					t.Helper()
					worker := f.Worker(t, session)
					var binding string
					if pull {
						binding = f.ConfirmAt(t, attempt, worker, revision)
					} else {
						binding = f.ConfirmRevision(t, attempt, worker, revision)
					}
					return f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished", Verdict: "pass", Commit: revision, Body: "{}"})
				}
				left := f.Take(t, "left", f.Team)
				leftReceipt := finish(left, "session-left", apitest.TaskWorkflowHead, true)
				finish(f.Take(t, "right", f.Team), "session-right", rightHead, false)
				join := f.Take(t, "join", f.Team)
				finish(join, "session-join", joinedHead, false)
				if original := apitest.TaskAttemptIn(t, f.Workflow(t), join); !original.PassStands ||
					!slices.ContainsFunc(original.Inputs, func(edge report.AttemptInput) bool { return edge.Attempt == left }) {
					t.Fatalf("the join never held the original left attempt: %+v", original)
				}

				var fix string
				if tc.fixHead != "" {
					f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
					fix = f.TakeReturned(t, "left", "", leftReceipt, nil, "build")
					returned := f.Workflow(t)
					if len(returned.CIFailures) != 1 || returned.CIFailures[0].Source != left ||
						returned.CIFailures[0].Fix != fix || fix == left || fix == "" {
						t.Fatalf("the failure did not start a distinct fix for left: %+v", returned.CIFailures)
					}
					if tc.fixHead != apitest.TaskWorkflowHead {
						apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, tc.fixHead, "open", f.Issue.Key)
						apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
					}
					finish(fix, "session-left-fix", tc.fixHead, true)
				}

				view := f.Workflow(t)
				checkSlot := apitest.TaskSlotIn(t, view, "check")
				standing := apitest.TaskAttemptIn(t, view, join).PassStands
				if tc.fixHead == changedHead {
					if standing || checkSlot.Ready || checkSlot.Attempt != "" {
						t.Fatalf("a different commit left the old join or its check usable: stands %t, check %+v", standing, checkSlot)
					}
					response := f.Call(t, http.MethodPost, "/tasks/check/take", f.Daemon,
						apitest.TakeTaskBody(f.Team, uuid.NewString(), checkSlot.ReadinessRevision))
					apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
					return
				}
				if !standing || !checkSlot.Ready {
					t.Fatalf("the existing join and its new check must be ready: stands %t, check %+v", standing, checkSlot)
				}
				check := f.Take(t, "check", f.Team)
				attempt := apitest.TaskAttemptIn(t, f.Workflow(t), check)
				if fix != "" && !slices.ContainsFunc(attempt.Inputs, func(edge report.AttemptInput) bool { return edge.Attempt == fix && edge.Attests }) {
					t.Fatalf("the new check did not attest the new fix attempt %s: %+v", fix, attempt.Inputs)
				}
				worker := f.Worker(t, "session-check-joined-fix")
				launch := func(revision string, pull int) *httptest.ResponseRecorder {
					t.Helper()
					response := f.Call(t, http.MethodPut, "/runs/"+check+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
						Session: worker.Token, TeamRun: f.Team, BindingID: uuid.NewString(), ReadinessRevision: f.LaunchRevision(t, check),
						Repository: apitest.SettlementRepo, Revision: revision, PullRequest: pull,
					})
					return response
				}
				if fix == "" {
					apitest.WantStatus(t, "refuse a supplied pull that omits the other joined inputs",
						launch(apitest.TaskWorkflowHead, apitest.SettlementPull), http.StatusConflict)
				}
				confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "launch the check on the original join",
					launch(joinedHead, 0), http.StatusOK))
				if confirmed.Placement == nil || confirmed.Placement.Revision != joinedHead || confirmed.Placement.PullRequest != 0 || attempt.JoinedInputAttempt != join {
					t.Fatalf("the check selected the wrong joined input: attempt %q, placement %+v, want %q at %s", attempt.JoinedInputAttempt, confirmed.Placement, join, joinedHead)
				}
			})
		}
	}
}
