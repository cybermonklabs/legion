//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestReopeningFoldedIssuePreservesPlanGrantOwnership(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"native", "outside"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			source := testserver.NewTaskWorkflowRig(t)
			project := core.LegionProjectOfForTest(source.Issue.Key)
			person := testserver.TourPerson("alice")
			parent := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the issue's Legion parent",
				apitest.DispatchRequest(t, source.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "title": "Parent receiving the folded work", "labels": []string{"legion"}, "force": true,
				}, "alice"), http.StatusCreated))
			apitest.WantStatus(t, "attach the issue to its parent", source.Call(t, http.MethodPatch, "", person,
				map[string]any{"parent": parent.Key}), http.StatusOK)
			foldArchitect := source.Worker(t, "session-parent-plan-fold")
			parentRig := source
			parentRig.Issue = parent
			apitest.WantStatus(t, "publish the proven parent architect", parentRig.Call(t, http.MethodPut, "/role-holder-session-set", source.Daemon,
				map[string]any{"holders": []map[string]string{{"role": "architect", "session": foldArchitect.Token}}}), http.StatusOK)
			document := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "plan.md", "The original plan.")
			read := func() legionkit.IssueWorkflowSnapshotForTest {
				t.Helper()
				return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read workflow and plan custody",
					source.Call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
			}

			holder := source
			var team string
			if mode == "native" {
				team = testserver.ActivateTaskTeam(t, source)
			} else {
				testserver.SetDefaultRepository(t, source.Handler, project, "acme/source")
				holder, team = testserver.ActiveTaskTeam(t, source.RouteTour)
				ready := read().PlanCustody
				if ready == nil || !ready.Ready {
					t.Fatalf("the source plan is not available for the outside team: %+v", ready)
				}
				apitest.WantStatus(t, "the outside team takes the source plan task", source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon,
					apitest.OutsideTaskTakeBody(holder.Issue.Key, team, ready.ReadinessRevision, "acme/source", "planner")), http.StatusOK)
			}
			architect := holder.Worker(t, "session-architect")
			custody := read().PlanCustody
			if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
				t.Fatalf("missing the selected plan grant for %s: %+v", team, custody)
			}
			selectPlan := func(caller testserver.TourCaller, generation int, attempt, id string) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"source": "default", "generation": generation,
					"tasks": []map[string]any{{"id": id, "role": "implementer"}, apitest.GraphTester("check", id)}}
				if attempt != "" {
					body["plan_attempt"], body["architect_session"] = attempt, architect.Token
				}
				return source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), caller, body)
			}
			edit := func(text string) *httptest.ResponseRecorder {
				t.Helper()
				return source.Serve(source.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
					Method: http.MethodPost, Pattern: "/api/v1/artifacts/" + document.ID + "/edits",
				}}), testserver.TourRequest{As: architect, Body: map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}},
				}}, ""))
			}
			original := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "the current grant selects its original task plan",
				selectPlan(holder.Daemon, 1, custody.Attempt, "work"), http.StatusOK))
			apitest.WantStatus(t, "the current proven architect edits the official plan", edit("The holder could edit before the fold."), http.StatusOK)
			originalText := apitest.StoredDocumentText(t, source.Database, document.ID)
			apitest.WantStatus(t, "move the child to verification before folding", source.Call(t, http.MethodPatch, "", person,
				map[string]any{"status": "testing"}), http.StatusOK)
			apitest.WantStatus(t, "the proven parent architect folds the source", source.Call(t, http.MethodPatch, "", foldArchitect,
				map[string]any{"status": "done", "folded_into": parent.Key, "fold_reason": "The parent carries the remaining work.",
					"expected_sequence": apitest.IssueLastSeq(t, source.Database, source.Issue.Key)}), http.StatusOK)
			apitest.WantStatus(t, "reopen before releasing the old plan", source.Call(t, http.MethodPatch, "", person,
				map[string]any{"status": "testing"}), http.StatusOK)
			before := read()
			outside := mode == "outside"
			held, err := core.ReadTaskPlanHolderForTest(t.Context(), source.Database.Pool, source.Issue.Key)
			if err != nil || !held.Recorded || held.Attempt != custody.Attempt || held.TeamIssue != holder.Issue.Key || held.TeamRun != team ||
				!before.Open || before.Plan == nil || before.Plan.ID != original.ID || before.PlanCustody == nil ||
				held.Current != outside || before.PlanCustody.ReleaseRequired == outside || before.PlanCustody.ClosedAt != nil {
				t.Fatalf("reopen must preserve the recorded grant and its owning team's authority: holder=%+v workflow=%+v err=%v", held, before, err)
			}
			if outside {
				apitest.WantStatus(t, "the source daemon cannot fall back to legacy selection",
					selectPlan(source.Daemon, 2, "", "fallback-write"), http.StatusForbidden)
				replacement := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "the same outside holder selects a plan after reopen",
					selectPlan(holder.Daemon, 2, custody.Attempt, "work"), http.StatusOK))
				apitest.WantStatus(t, "the same outside architect edits the official plan after reopen",
					edit("The outside holder could still edit after reopen."), http.StatusOK)
				if after := read(); after.Plan == nil || after.Plan.ID != replacement.ID || after.PlanCustody == nil ||
					after.PlanCustody.Attempt != custody.Attempt || after.PlanCustody.TeamRun != team {
					t.Fatalf("the outside holder's write changed its grant: %+v", after)
				}
				return
			}

			refuse := func(what string, response *httptest.ResponseRecorder, code string) {
				t.Helper()
				if response.Code != http.StatusConflict || apitest.ResponseCode(t, response) != code {
					t.Errorf("%s returned %d %s, want 409 %s", what, response.Code, response.Body, code)
				}
			}
			refuse("the revoked exact grant selects a new plan", selectPlan(holder.Daemon, 2, custody.Attempt, "old-grant-write"), "RUN_REPORT_CONFLICT")
			refuse("the source daemon falls back to legacy selection", selectPlan(source.Daemon, 3, "", "fallback-write"), "RUN_REPORT_CONFLICT")
			refuse("the old architect edits the still-protected plan document", edit("A new edit after the fold."), "STATE_STALE")
			if after := read(); !reflect.DeepEqual(before.Plan, after.Plan) {
				t.Errorf("a refused selection changed the original plan: before=%+v after=%+v", before.Plan, after.Plan)
			}
			if after := apitest.StoredDocumentText(t, source.Database, document.ID); after != originalText {
				t.Errorf("a refused edit changed the official plan text from %q to %q", originalText, after)
			}
		})
	}
}
