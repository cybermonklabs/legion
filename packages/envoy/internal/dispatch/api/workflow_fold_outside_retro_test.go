package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
			project := legionProjectOf(f.issue.Key)
			person := tourPerson("alice")
			parent := decodeBody[tourIssue](t, wantStatus(t, "create the source's Legion parent",
				dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "title": "Parent collecting the folded work", "labels": []string{"legion"}, "force": true,
				}, "alice"), http.StatusCreated))
			wantStatus(t, "attach the verifying source to its parent", f.call(t, http.MethodPatch, "", person,
				map[string]any{"parent": parent.Key, "status": "testing"}), http.StatusOK)
			architect := f.worker(t, "session-parent-fold-outside-retro")
			parentRig := f.taskWorkflowRig
			parentRig.issue = parent
			wantStatus(t, "publish the proven parent architect", parentRig.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
				map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
			setDefaultRepository(t, f.handler, project, settlementRepo)
			seedExec(t, f.database, "attribute the source pull to the child", `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key)
			verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)

			join := f.take(t, "join", f.team)
			f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-outside-retro-reviewer")
			f.reportReview(t, review, f.confirmAt(t, review, reviewer, taskWorkflowHead), reviewer, "pass")
			generated := generatedRoleSlots(f.workflow(t), "join", "review")
			index := slices.IndexFunc(generated, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" && slot.Ready })
			if index < 0 {
				t.Fatalf("the reviewed source has no ready generated retro: %+v", generated)
			}
			slot := generated[index]
			executing, team := activeTaskTeam(t, f.routeTour)
			take := outsideTaskTakeBody(executing.issue.Key, team, slot.ReadinessRevision, settlementRepo, slot.Role)
			grant := decodeBody[workflowstore.TaskGrant](t, wantStatus(t, "the active outside team takes the generated retro with its matching capability",
				f.call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", executing.daemon, take), http.StatusOK))
			before := f.workflow(t)
			held := taskSlotIn(t, before, slot.ID)
			attempt := taskAttemptIn(t, before, grant.Attempt)
			if !before.Open || grant.Task != slot.Key || grant.TeamRun != team || held.Attempt != grant.Attempt || !held.LaunchReady ||
				!attempt.Current || attempt.TeamIssue != executing.issue.Key || attempt.TeamRun != team || len(attempt.Launches) != 0 {
				t.Fatalf("the open source must hold the outside team's generated retro without a launch: slot=%+v attempt=%+v", held, attempt)
			}

			if tc.disposition == model.IssueCloseCancelled {
				wantStatus(t, "the proven architect folds the source", f.call(t, http.MethodPatch, "", architect, map[string]any{
					"status": "done", "folded_into": parent.Key, "fold_reason": "The parent takes over remaining local work.", "expected_sequence": before.Revision,
				}), http.StatusOK)
			} else {
				wantStatus(t, "a person closes the source ordinarily", f.call(t, http.MethodPatch, "", person,
					map[string]any{"status": "done"}), http.StatusOK)
			}
			state := decodeBody[issueCloseState](t, wantStatus(t, "read the real close disposition",
				f.call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
			if state.State != "closed" || state.Disposition == nil || *state.Disposition != tc.disposition {
				t.Fatalf("close receipt = %+v, want closed with disposition %s", state, tc.disposition)
			}
			closed := f.workflow(t)
			stillHeld := taskSlotIn(t, closed, slot.ID)
			unlaunched := taskAttemptIn(t, closed, grant.Attempt)
			if stillHeld.Attempt != grant.Attempt || stillHeld.TeamRun != team || stillHeld.ClosedAt != nil || stillHeld.ReleaseRequired ||
				unlaunched.TeamIssue != executing.issue.Key || len(unlaunched.Launches) != 0 {
				t.Fatalf("close changed the unlaunched outside grant: slot=%+v attempt=%+v", stillHeld, unlaunched)
			}
			worker := executing.worker(t, "session-first-outside-retro")
			started := f.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1", executing.daemon, report.Binding{
				TeamRun: team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
				ReadinessRevision: stillHeld.ReadinessRevision, Repository: settlementRepo, PullRequest: settlementPull, Revision: taskWorkflowHead,
			})
			if started.Code != tc.launchStatus || tc.launchStatus == http.StatusConflict && responseCode(t, started) != "RUN_REPORT_CONFLICT" {
				t.Errorf("first confirmation after %s returned %d %s, want %d", tc.name, started.Code, started.Body, tc.launchStatus)
			}
			final := taskAttemptIn(t, f.workflow(t), grant.Attempt)
			if tc.launchStatus == http.StatusConflict && len(final.Launches) != 0 {
				t.Errorf("a folded source acquired a new launch for the previously unlaunched outside retro: %+v", final.Launches)
			}
			if tc.launchStatus == http.StatusOK && (len(final.Launches) != 1 || final.Launches[0].Session != worker.Token) {
				t.Errorf("ordinary close did not retain authority for the first held retro launch: %+v", final.Launches)
			}
		})
	}
}
