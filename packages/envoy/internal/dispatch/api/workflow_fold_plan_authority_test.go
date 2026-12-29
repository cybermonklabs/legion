package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestReopeningFoldedIssuePreservesPlanGrantOwnership(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"native", "outside"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			source := newTaskWorkflowRig(t)
			project := legionProjectOf(source.issue.Key)
			person := tourPerson("alice")
			parent := decodeBody[tourIssue](t, wantStatus(t, "create the issue's Legion parent",
				dispatchRequest(t, source.handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "title": "Parent receiving the folded work", "labels": []string{"legion"}, "force": true,
				}, "alice"), http.StatusCreated))
			wantStatus(t, "attach the issue to its parent", source.call(t, http.MethodPatch, "", person,
				map[string]any{"parent": parent.Key}), http.StatusOK)
			foldArchitect := source.worker(t, "session-parent-plan-fold")
			parentRig := source
			parentRig.issue = parent
			wantStatus(t, "publish the proven parent architect", parentRig.call(t, http.MethodPut, "/role-holder-session-set", source.daemon,
				map[string]any{"holders": []map[string]string{{"role": "architect", "session": foldArchitect.Token}}}), http.StatusOK)
			document := uploadIssueDocument(t, source.handler, source.issue.Key, "plan.md", "The original plan.")
			read := func() issueWorkflowSnapshot {
				t.Helper()
				return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read workflow and plan custody",
					source.call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
			}

			holder := source
			var team string
			if mode == "native" {
				team = activateTaskTeam(t, source)
			} else {
				setDefaultRepository(t, source.handler, project, "acme/source")
				holder, team = activeTaskTeam(t, source.routeTour)
				ready := read().PlanCustody
				if ready == nil || !ready.Ready {
					t.Fatalf("the source plan is not available for the outside team: %+v", ready)
				}
				wantStatus(t, "the outside team takes the source plan task", source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon,
					outsideTaskTakeBody(holder.issue.Key, team, ready.ReadinessRevision, "acme/source", "planner")), http.StatusOK)
			}
			architect := holder.worker(t, "session-architect")
			custody := read().PlanCustody
			if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
				t.Fatalf("missing the selected plan grant for %s: %+v", team, custody)
			}
			selectPlan := func(caller tourCaller, generation int, attempt, id string) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"source": "default", "generation": generation,
					"tasks": []map[string]any{{"id": id, "role": "implementer"}}}
				if attempt != "" {
					body["plan_attempt"], body["architect_session"] = attempt, architect.Token
				}
				return source.call(t, http.MethodPut, "/plans/"+uuid.NewString(), caller, body)
			}
			edit := func(text string) *httptest.ResponseRecorder {
				t.Helper()
				return source.serve(source.request(t, apiRoute{routeRow: routeRow{
					Method: http.MethodPost, Pattern: "/api/v1/artifacts/" + document.ID + "/edits",
				}}, tourRequest{As: architect, Body: map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}},
				}}, ""))
			}
			original := decodeBody[model.PlanRecord](t, wantStatus(t, "the current grant selects its original task plan",
				selectPlan(holder.daemon, 1, custody.Attempt, "work"), http.StatusOK))
			wantStatus(t, "the current proven architect edits the official plan", edit("The holder could edit before the fold."), http.StatusOK)
			originalText := storedDocumentText(t, source.database, document.ID)
			wantStatus(t, "move the child to verification before folding", source.call(t, http.MethodPatch, "", person,
				map[string]any{"status": "testing"}), http.StatusOK)
			wantStatus(t, "the proven parent architect folds the source", source.call(t, http.MethodPatch, "", foldArchitect,
				map[string]any{"status": "done", "folded_into": parent.Key, "fold_reason": "The parent carries the remaining work.",
					"expected_sequence": issueLastSeq(t, source.database, source.issue.Key)}), http.StatusOK)
			wantStatus(t, "reopen before releasing the old plan", source.call(t, http.MethodPatch, "", person,
				map[string]any{"status": "testing"}), http.StatusOK)
			before := read()
			outside := mode == "outside"
			held, err := readTaskPlanHolder(t.Context(), source.database.Pool, source.issue.Key)
			if err != nil || !held.Recorded || held.Attempt != custody.Attempt || held.TeamIssue != holder.issue.Key || held.TeamRun != team ||
				!before.Open || before.Plan == nil || before.Plan.ID != original.ID || before.PlanCustody == nil ||
				held.Current != outside || before.PlanCustody.ReleaseRequired == outside || before.PlanCustody.ClosedAt != nil {
				t.Fatalf("reopen must preserve the recorded grant and its owning team's authority: holder=%+v workflow=%+v err=%v", held, before, err)
			}
			if outside {
				wantStatus(t, "the source daemon cannot fall back to legacy selection",
					selectPlan(source.daemon, 2, "", "fallback-write"), http.StatusForbidden)
				replacement := decodeBody[model.PlanRecord](t, wantStatus(t, "the same outside holder selects a plan after reopen",
					selectPlan(holder.daemon, 2, custody.Attempt, "work"), http.StatusOK))
				wantStatus(t, "the same outside architect edits the official plan after reopen",
					edit("The outside holder could still edit after reopen."), http.StatusOK)
				if after := read(); after.Plan == nil || after.Plan.ID != replacement.ID || after.PlanCustody == nil ||
					after.PlanCustody.Attempt != custody.Attempt || after.PlanCustody.TeamRun != team {
					t.Fatalf("the outside holder's write changed its grant: %+v", after)
				}
				return
			}

			refuse := func(what string, response *httptest.ResponseRecorder, code string) {
				t.Helper()
				if response.Code != http.StatusConflict || responseCode(t, response) != code {
					t.Errorf("%s returned %d %s, want 409 %s", what, response.Code, response.Body, code)
				}
			}
			refuse("the revoked exact grant selects a new plan", selectPlan(holder.daemon, 2, custody.Attempt, "old-grant-write"), "RUN_REPORT_CONFLICT")
			refuse("the source daemon falls back to legacy selection", selectPlan(source.daemon, 3, "", "fallback-write"), "RUN_REPORT_CONFLICT")
			refuse("the old architect edits the still-protected plan document", edit("A new edit after the fold."), "STATE_STALE")
			if after := read(); !reflect.DeepEqual(before.Plan, after.Plan) {
				t.Errorf("a refused selection changed the original plan: before=%+v after=%+v", before.Plan, after.Plan)
			}
			if after := storedDocumentText(t, source.database, document.ID); after != originalText {
				t.Errorf("a refused edit changed the official plan text from %q to %q", originalText, after)
			}
		})
	}
}
