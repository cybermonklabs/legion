//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestFoldedIssueKeepsConfirmedGeneratedRetroReportOnlyAsHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, disposition, receiptState string
		wantAuthority                   int
		reopen                          bool
	}{
		{"ordinary close", model.IssueCloseOrdinary, report.Accepted, http.StatusOK, false},
		{"folded close", model.IssueCloseCancelled, report.Historical, http.StatusConflict, false},
		{"reopened before release", model.IssueCloseCancelled, report.Historical, http.StatusConflict, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
			project := core.LegionProjectOfForTest(f.Issue.Key)
			parent := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the Legion parent",
				apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "title": "The parent takes over the work", "labels": []string{"legion"}, "force": true,
				}, "alice"), http.StatusCreated))
			person := testserver.TourPerson("alice")
			apitest.WantStatus(t, "attach the verifying child to its parent", f.Call(t, http.MethodPatch, "", person,
				map[string]any{"parent": parent.Key, "status": "testing"}), http.StatusOK)
			architect := f.Worker(t, "session-parent-fold-architect")
			parentRig := f.TaskWorkflowRig
			parentRig.Issue = parent
			apitest.WantStatus(t, "the daemon publishes the parent's proven architect",
				parentRig.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon, map[string]any{
					"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}},
				}), http.StatusOK)
			testserver.SetDefaultRepository(t, f.Handler, project, apitest.SettlementRepo)
			apitest.SeedExec(t, f.Database, "attribute the source pull to the child", `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)

			join := f.Take(t, "join", f.Team)
			f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			review := f.Take(t, "review", f.Team)
			reviewer := f.Worker(t, "session-fold-retro-reviewer")
			f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
			generated := generatedRoleSlots(f.Workflow(t), "join", "review")
			index := slices.IndexFunc(generated, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" && slot.Ready })
			if index < 0 {
				t.Fatalf("the reviewed source produced no ready generated retro: %+v", generated)
			}
			slot := generated[index]
			takePath := "/tasks/" + url.PathEscape(slot.Key) + "/take"
			take := apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)
			grant := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "take the generated retro",
				f.Call(t, http.MethodPost, takePath, f.Daemon, take), http.StatusOK))
			if grant.Attempt == "" || grant.Task != slot.Key || grant.TeamRun != f.Team {
				t.Fatalf("take granted %+v, want the generated retro %s for %s", grant, slot.Key, f.Team)
			}
			worker := f.Worker(t, "session-fold-retro-worker")
			binding := f.ConfirmAt(t, grant.Attempt, worker, apitest.TaskWorkflowHead)
			before := f.Workflow(t)
			confirmed := apitest.TaskAttemptIn(t, before, grant.Attempt)
			if launch := confirmed.LatestLaunch(); !before.Open || !confirmed.Current || confirmed.Report != nil ||
				launch == nil || launch.Session != worker.Token || launch.Retired || len(confirmed.Launches) != 1 {
				t.Fatalf("before close, want the open child's bound generated retro: %+v", confirmed)
			}
			runPath := "/runs/" + grant.Attempt
			launchEligibility := func() *httptest.ResponseRecorder {
				request := f.RequestFor(t, http.MethodGet, runPath+"/launches/1?task="+url.QueryEscape(slot.Key), f.Daemon, nil)
				request.Header.Set("X-Dispatch-Task-Session", worker.Token)
				request.Header.Set("X-Dispatch-Task-Team", f.Team)
				request.Header.Set("X-Dispatch-Task-Binding", binding)
				return f.Serve(request)
			}
			apitest.WantStatus(t, "the confirmed launch is eligible before close", launchEligibility(), http.StatusOK)

			if tc.disposition == model.IssueCloseCancelled {
				apitest.WantStatus(t, "the proven parent architect folds the child", f.Call(t, http.MethodPatch, "", architect, map[string]any{
					"status": "done", "folded_into": parent.Key, "fold_reason": "The parent takes over the work.", "expected_sequence": before.Revision,
				}), http.StatusOK)
			} else {
				apitest.WantStatus(t, "a person closes the child ordinarily", f.Call(t, http.MethodPatch, "", person,
					map[string]any{"status": "done"}), http.StatusOK)
			}
			state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the actual close disposition",
				f.Call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
			if state.State != "closed" || state.Disposition == nil || *state.Disposition != tc.disposition {
				t.Fatalf("close receipt = %+v, want closed with disposition %s", state, tc.disposition)
			}

			if tc.reopen {
				apitest.WantStatus(t, "reopen the folded child before releasing its retro", f.Call(t, http.MethodPatch, "", person,
					map[string]any{"status": "testing"}), http.StatusOK)
			}
			workflow := f.Workflow(t)
			held := apitest.TaskSlotIn(t, workflow, slot.ID)
			if tc.reopen {
				attempt := apitest.TaskAttemptIn(t, workflow, grant.Attempt)
				if !workflow.Open || held.Attempt != grant.Attempt || held.ClosedAt != nil || held.Cancelled ||
					!reflect.DeepEqual(attempt.LatestLaunch(), confirmed.LatestLaunch()) {
					t.Fatalf("reopen must leave the original unreleased retro and launch in place: slot=%+v attempt=%+v", held, attempt)
				}
			}
			if held.Attempt != grant.Attempt || held.LaunchReady != (tc.wantAuthority == http.StatusOK) {
				t.Errorf("after %s, the original retro has launch_ready=%t, want %t with the same attempt: %+v",
					tc.name, held.LaunchReady, tc.wantAuthority == http.StatusOK, held)
			}
			if held.ReleaseRequired != (tc.disposition == model.IssueCloseCancelled) {
				t.Errorf("after %s, release_required = %t for the original retro", tc.name, held.ReleaseRequired)
			}
			if !apitest.TaskAttemptIn(t, workflow, join).PassStands || !apitest.TaskAttemptIn(t, workflow, review).PassStands {
				t.Errorf("after %s, the source or reviewer lost its previously earned pass", tc.name)
			}
			renewed := f.Call(t, http.MethodPost, takePath, f.Daemon, take)
			if renewed.Code != tc.wantAuthority || tc.wantAuthority == http.StatusConflict && apitest.ResponseCode(t, renewed) != "RUN_REPORT_CONFLICT" {
				t.Errorf("after %s, replay of the original take answered %d %s, want %d", tc.name, renewed.Code, renewed.Body, tc.wantAuthority)
			} else if tc.wantAuthority == http.StatusOK && apitest.DecodeBody[workflowstore.TaskGrant](t, renewed) != grant {
				t.Errorf("ordinary close changed the replayed grant: %s", renewed.Body)
			}
			if eligibility := launchEligibility(); eligibility.Code != tc.wantAuthority ||
				tc.wantAuthority == http.StatusConflict && apitest.ResponseCode(t, eligibility) != "RUN_REPORT_CONFLICT" {
				t.Errorf("after %s, the confirmed launch's eligibility answered %d %s, want %d", tc.name, eligibility.Code, eligibility.Body, tc.wantAuthority)
			}
			if tc.reopen {
				apitest.WantStatus(t, "reject the old worker's direct launch eligibility lookup",
					f.Call(t, http.MethodGet, runPath+"/launches/1?task="+url.QueryEscape(slot.Key), worker, nil), http.StatusConflict)
				apitest.WantStatus(t, "reject confirmation of the old exact launch", f.Call(t, http.MethodPut, runPath+"/launches/1",
					f.Daemon, report.Binding{TeamRun: f.Team, Session: worker.Token, BindingID: binding, AgentKey: worker.Token,
						Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: apitest.TaskWorkflowHead, ReadinessRevision: held.ReadinessRevision}),
					http.StatusConflict)
				apitest.WantStatus(t, "require release before another take of the same task", f.Call(t, http.MethodPost, takePath,
					f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), held.ReadinessRevision)), http.StatusConflict)
			}

			rating, reason := 4, "The plan covered the remaining work."
			facts := report.Facts{Summary: "Retro finished after the child closed", Verdict: "pass", Rating: &rating, RatingReason: &reason}
			accepted := f.EventCount(t, f.Issue.Key, report.Event)
			first := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the exact late retro report",
				f.Submit(t, grant.Attempt, binding, worker, facts), http.StatusOK))
			if first.Status != tc.receiptState || first.ID == "" || first.Run != grant.Attempt || first.Launch != 1 ||
				first.Session != worker.Token || !first.Facts.SameAs(facts) {
				t.Errorf("after %s, the exact report returned %+v, want a %s receipt with its original facts", tc.name, first, tc.receiptState)
			}
			attempt := apitest.TaskAttemptIn(t, f.Workflow(t), grant.Attempt)
			if tc.receiptState == report.Accepted {
				if attempt.Report == nil || attempt.Report.ID != first.ID || !attempt.PassStands {
					t.Errorf("ordinary close lost the retro's accepted passing report: %+v", attempt)
				}
				return
			}
			if attempt.Report != nil || attempt.PassStands || attempt.Decision != "" {
				t.Errorf("folded retro acquired a current report or decision: %+v", attempt)
			}
			for _, response := range []*httptest.ResponseRecorder{
				f.Submit(t, grant.Attempt, binding, worker, facts),
				f.Call(t, http.MethodGet, runPath+"/reports/"+first.ID, worker, nil),
			} {
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay or reload the late receipt", response, http.StatusOK))
				if !reflect.DeepEqual(receipt, first) {
					t.Errorf("reading the late receipt changed it from %+v to %+v", first, receipt)
				}
			}
			changed := facts
			changed.Summary = "A different report from the same launch"
			apitest.WantStatus(t, "refuse a changed historical retry", f.Submit(t, grant.Attempt, binding, worker, changed), http.StatusConflict)
			if n := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, f.Issue.Key, grant.Attempt); n != 1 {
				t.Errorf("the historical submission and exact replay wrote %d receipts, want one", n)
			}
			if got := f.EventCount(t, f.Issue.Key, report.Event); got != accepted {
				t.Errorf("the historical submission and exact replay emitted %d current report events, want zero", got-accepted)
			}
			if tc.reopen {
				releasePath := "/tasks/" + url.PathEscape(slot.Key) + "/release"
				release := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the exact old retro grant",
					f.Call(t, http.MethodPost, releasePath+"/close", f.Daemon,
						map[string]string{"team_run": f.Team, "attempt": grant.Attempt}), http.StatusOK))
				if release.Task != slot.Key || release.ClosedAt == nil || release.ReleaseID == "" ||
					!slices.Equal(release.Launches, []workflowstore.LaunchEnd{{Attempt: grant.Attempt, Number: 1}}) {
					t.Fatalf("release closed %+v, want the original confirmed launch", release)
				}
				waiting := apitest.TaskSlotIn(t, f.Workflow(t), slot.ID)
				if waiting.Attempt != grant.Attempt || !waiting.ReleaseRequired || waiting.ClosedAt == nil {
					t.Fatalf("release close must keep the original attempt visible until open: %+v", waiting)
				}
				apitest.WantStatus(t, "open the grant after proving its old process ended", f.Call(t, http.MethodPost,
					releasePath+"/open", person, map[string]any{
						"team_run": f.Team, "release_id": release.ReleaseID, "ended": release.Launches, "verified_team_stop": true,
					}), http.StatusOK)
				apitest.WantStatus(t, "the person resumes the reopened child with a Todo: until then the fold's stop refuses the replacement's launch, "+
					"and the stop fence names its take among the paths it will fence (dispatch://INFRA-3570/artifact/r35-custody81-stop-fence-contract-221b9026-md); "+
					"whether a take under the stop is granted until then is dispatch://INFRA-10355",
					f.Call(t, http.MethodPatch, "", person, map[string]any{"status": "todo"}), http.StatusOK)
				ready := apitest.TaskSlotIn(t, f.Workflow(t), slot.ID)
				if ready.Attempt != "" || ready.ReleaseRequired || !ready.Ready {
					t.Fatalf("the released slot must accept a replacement: %+v", ready)
				}
				replacement := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "take a replacement for the same retro",
					f.Call(t, http.MethodPost, takePath, f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), ready.ReadinessRevision)), http.StatusOK))
				if replacement.Attempt == "" || replacement.Attempt == grant.Attempt || replacement.Task != grant.Task {
					t.Fatalf("replacement = %+v, want a new attempt for the same task as %+v", replacement, grant)
				}
				replacementWorker := f.Worker(t, "session-replacement-fold-retro")
				replacementBinding := f.ConfirmAt(t, replacement.Attempt, replacementWorker, apitest.TaskWorkflowHead)
				f.ReportFor(t, replacement.Attempt, replacementBinding, replacementWorker, facts)
				if after := apitest.TaskAttemptIn(t, f.Workflow(t), replacement.Attempt); !after.PassStands {
					t.Fatalf("replacement retro could not earn a standing pass: %+v", after)
				}
				replayed := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the old historical report after replacement",
					f.Submit(t, grant.Attempt, binding, worker, facts), http.StatusOK))
				if !reflect.DeepEqual(replayed, first) {
					t.Fatalf("replacement changed the old historical receipt from %+v to %+v", first, replayed)
				}
			}
		})
	}
}
