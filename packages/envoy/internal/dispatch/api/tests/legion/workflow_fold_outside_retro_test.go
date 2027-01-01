//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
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

func TestFoldedSourceRefusesFirstLaunchOfHeldOutsideGeneratedRetro(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, disposition string
		launchStatus      int
	}{
		{"ordinary close", model.IssueCloseOrdinary, http.StatusOK},
		{"folded close", model.IssueCloseCancelled, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
			project := core.LegionProjectOfForTest(f.Issue.Key)
			person := testserver.TourPerson("alice")
			parent := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the source's Legion parent",
				apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "title": "Parent collecting the folded work", "labels": []string{"legion"}, "force": true,
				}, "alice"), http.StatusCreated))
			apitest.WantStatus(t, "attach the verifying source to its parent", f.Call(t, http.MethodPatch, "", person,
				map[string]any{"parent": parent.Key, "status": "testing"}), http.StatusOK)
			architect := f.Worker(t, "session-parent-fold-outside-retro")
			parentRig := f.TaskWorkflowRig
			parentRig.Issue = parent
			apitest.WantStatus(t, "publish the proven parent architect", parentRig.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
				map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
			testserver.SetDefaultRepository(t, f.Handler, project, apitest.SettlementRepo)
			apitest.SeedExec(t, f.Database, "attribute the source pull to the child", `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)

			join := f.Take(t, "join", f.Team)
			f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			review := f.Take(t, "review", f.Team)
			reviewer := f.Worker(t, "session-outside-retro-reviewer")
			f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
			generated := generatedRoleSlots(f.Workflow(t), "join", "review")
			index := slices.IndexFunc(generated, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" && slot.Ready })
			if index < 0 {
				t.Fatalf("the reviewed source has no ready generated retro: %+v", generated)
			}
			slot := generated[index]
			executing, team := testserver.ActiveTaskTeam(t, f.RouteTour)
			take := apitest.OutsideTaskTakeBody(executing.Issue.Key, team, slot.ReadinessRevision, apitest.SettlementRepo, slot.Role)
			grant := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "the active outside team takes the generated retro with its matching capability",
				f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", executing.Daemon, take), http.StatusOK))
			before := f.Workflow(t)
			held := apitest.TaskSlotIn(t, before, slot.ID)
			attempt := apitest.TaskAttemptIn(t, before, grant.Attempt)
			if !before.Open || grant.Task != slot.Key || grant.TeamRun != team || held.Attempt != grant.Attempt || !held.LaunchReady ||
				!attempt.Current || attempt.TeamIssue != executing.Issue.Key || attempt.TeamRun != team || len(attempt.Launches) != 0 {
				t.Fatalf("the open source must hold the outside team's generated retro without a launch: slot=%+v attempt=%+v", held, attempt)
			}

			if tc.disposition == model.IssueCloseCancelled {
				apitest.WantStatus(t, "the proven architect folds the source", f.Call(t, http.MethodPatch, "", architect, map[string]any{
					"status": "done", "folded_into": parent.Key, "fold_reason": "The parent takes over remaining local work.", "expected_sequence": before.Revision,
				}), http.StatusOK)
			} else {
				apitest.WantStatus(t, "a person closes the source ordinarily", f.Call(t, http.MethodPatch, "", person,
					map[string]any{"status": "done"}), http.StatusOK)
			}
			state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the real close disposition",
				f.Call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
			if state.State != "closed" || state.Disposition == nil || *state.Disposition != tc.disposition {
				t.Fatalf("close receipt = %+v, want closed with disposition %s", state, tc.disposition)
			}
			closed := f.Workflow(t)
			stillHeld := apitest.TaskSlotIn(t, closed, slot.ID)
			unlaunched := apitest.TaskAttemptIn(t, closed, grant.Attempt)
			if stillHeld.Attempt != grant.Attempt || stillHeld.TeamRun != team || stillHeld.ClosedAt != nil || stillHeld.ReleaseRequired ||
				unlaunched.TeamIssue != executing.Issue.Key || len(unlaunched.Launches) != 0 {
				t.Fatalf("close changed the unlaunched outside grant: slot=%+v attempt=%+v", stillHeld, unlaunched)
			}
			worker := executing.Worker(t, "session-first-outside-retro")
			started := f.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1", executing.Daemon, report.Binding{
				TeamRun: team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
				ReadinessRevision: stillHeld.ReadinessRevision, Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: apitest.TaskWorkflowHead,
			})
			if started.Code != tc.launchStatus || tc.launchStatus == http.StatusConflict && apitest.ResponseCode(t, started) != "RUN_REPORT_CONFLICT" {
				t.Errorf("first confirmation after %s returned %d %s, want %d", tc.name, started.Code, started.Body, tc.launchStatus)
			}
			final := apitest.TaskAttemptIn(t, f.Workflow(t), grant.Attempt)
			if tc.launchStatus == http.StatusConflict && len(final.Launches) != 0 {
				t.Errorf("a folded source acquired a new launch for the previously unlaunched outside retro: %+v", final.Launches)
			}
			if tc.launchStatus == http.StatusOK && (len(final.Launches) != 1 || final.Launches[0].Session != worker.Token) {
				t.Errorf("ordinary close did not retain authority for the first held retro launch: %+v", final.Launches)
			}
		})
	}
}
