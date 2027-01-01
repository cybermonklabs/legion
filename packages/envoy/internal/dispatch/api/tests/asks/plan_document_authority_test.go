//go:build testhooks

package asks_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestPlanDocumentWritesRequireTheCurrentPlanHolder(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	const original = "The original plan paragraph."
	official := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "plan.md", original)
	selected := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "workflow.md", original+"\n\n:::plan_task{#work}\nCarry out the work.\n:::\n")
	notes := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "notes.md", original)
	apitest.WantStatus(t, "select the workflow document by version", source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{apitest.GraphTask("work")}}), http.StatusOK)

	edit := func(t *testing.T, actor testserver.TourCaller, document, text string, status int) {
		t.Helper()
		request := source.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/artifacts/" + document + "/edits"}}),
			testserver.TourRequest{As: actor, Body: map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}}, "summary": text,
			}}, "")
		response := source.Serve(request)
		if response.Code != status {
			t.Errorf("edit %s as %s%s got %d, want %d: %s", document, actor.Login, actor.Token, response.Code, status, response.Body.String())
		}
		if stored := apitest.StoredDocumentText(t, source.Database, document); strings.Contains(stored, text) != (status == http.StatusOK) {
			t.Errorf("stored text after edit to %s as %s%s = %q, want %q present: %t", document, actor.Login, actor.Token, stored, text, status == http.StatusOK)
		}
	}
	edit(t, testserver.TourPerson("alice"), official.ID, "Written before plan custody.", http.StatusOK)

	holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	contributor, contributingTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
	planRevision := func() int64 {
		t.Helper()
		workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source workflow",
			source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
		if workflow.PlanCustody == nil || workflow.PlanCustody.ReadinessRevision < 1 {
			t.Fatalf("no plan task in the source workflow: %+v", workflow)
		}
		return workflow.PlanCustody.ReadinessRevision
	}
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the source plan",
		source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon,
			apitest.OutsideTaskTakeBody(holder.Issue.Key, team, planRevision(), "acme/source", "planner")), http.StatusOK))
	tasks := source.Snapshot(t).Plan.Tasks
	if len(tasks) != 1 || tasks[0].ID != "work" || tasks[0].BlockID == "" {
		t.Fatalf("the selected plan has no block identity for its implementation task: %+v", tasks)
	}
	taskKey := tasks[0].BlockID
	contribution := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take an implementation task on the same source issue",
		source.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(taskKey)+"/take", contributor.Daemon,
			apitest.OutsideTaskTakeBody(contributor.Issue.Key, contributingTeam, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	if grant.Attempt == "" || contribution.Attempt == "" || grant.Attempt == contribution.Attempt {
		t.Fatalf("want distinct plan and implementation grants, got %+v and %+v", grant, contribution)
	}
	previous := holder.Worker(t, "session-architect")
	apitest.WantStatus(t, "replace the architect of the plan holder", holder.Call(t, http.MethodPut, "/role-holder-session-set", holder.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": "session-plan-replacement"}}}), http.StatusOK)
	current := holder.Worker(t, "session-plan-replacement")
	worker := contributor.Worker(t, "session-plan-contributor")
	apitest.WantStatus(t, "confirm the contributor's implementation on the source issue",
		source.Call(t, http.MethodPut, "/runs/"+contribution.Attempt+"/launches/1", contributor.Daemon, map[string]any{
			"team_run": contributingTeam, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": source.LaunchRevision(t, contribution.Attempt),
		}), http.StatusOK)
	apitest.WantStatus(t, "the contributor can work the exact implementation attempt",
		source.Call(t, http.MethodGet, "/runs/"+contribution.Attempt+"/launches/1?task="+url.QueryEscape(taskKey), worker, nil), http.StatusOK)

	t.Run("contributor cannot edit the official role", func(t *testing.T) {
		edit(t, worker, official.ID, "A contributor edits the official plan.", http.StatusForbidden)
	})
	t.Run("contributor cannot edit the selected source", func(t *testing.T) {
		edit(t, worker, selected.ID, "A contributor edits the selected source.", http.StatusForbidden)
	})
	t.Run("an upload over the plan and its dry run judge the writer alike", func(t *testing.T) {
		const text = "An upload over the official plan."
		standing := apitest.DecodeBody[struct{ Token string }](t, apitest.WantStatus(t, "read the token of the official plan",
			apitest.DispatchRequest(t, source.Handler, http.MethodGet, "/api/v2/artifacts/"+official.ID+"?include=text", nil, "alice"), http.StatusOK)).Token
		send := func(actor testserver.TourCaller, query url.Values) (int, string) {
			query.Set("issue", source.Issue.Key)
			response := source.Serve(source.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/artifacts"}}),
				testserver.TourRequest{As: actor, Query: query, Body: map[string]any{
					"name": "plan.md", "content": text, "precondition": map[string]any{"document": standing},
				}}, ""))
			return response.Code, response.Body.String()
		}
		status, refusal := send(worker, url.Values{})
		if status != http.StatusForbidden || !strings.Contains(refusal, apicode.RunReportForbidden.Name()) {
			t.Errorf("the contributor's upload answered %d %s, want 403 %s", status, refusal, apicode.RunReportForbidden.Name())
		}
		if tried, said := send(worker, url.Values{"dry_run": {"true"}}); tried != status || said != refusal {
			t.Errorf("the contributor's dry run answered %d %s, want the upload's %d %s", tried, said, status, refusal)
		}
		if tried, said := send(current, url.Values{"dry_run": {"true"}}); tried != http.StatusOK {
			t.Errorf("the holder's dry run answered %d %s, want 200", tried, said)
		}
		if stored := apitest.StoredDocumentText(t, source.Database, official.ID); strings.Contains(stored, text) {
			t.Errorf("a dry run or a refused upload wrote the plan: %q", stored)
		}
	})
	t.Run("unrelated same-issue notes retain their own authority", func(t *testing.T) {
		edit(t, worker, notes.ID, "A contributor edits separate notes.", http.StatusOK)
	})
	t.Run("replaced architect cannot edit", func(t *testing.T) {
		edit(t, previous, official.ID, "The replaced architect edits the official plan.", http.StatusForbidden)
	})
	t.Run("current holder edits both plan documents", func(t *testing.T) {
		edit(t, current, official.ID, "The holder revises the official plan.", http.StatusOK)
		edit(t, current, selected.ID, "The holder revises the selected source.", http.StatusOK)
	})

	release := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "close the holder's plan attempt", source.Call(t, http.MethodPost, "/tasks/@plan/release/close", testserver.TourPerson("alice"),
		map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	t.Run("closed grant cannot edit", func(t *testing.T) {
		edit(t, current, official.ID, "An architect edits after the grant closes.", http.StatusConflict)
	})
	apitest.WantStatus(t, "release the plan after confirming there are no planner launches", source.Call(t, http.MethodPost, "/tasks/@plan/release/open", testserver.TourPerson("alice"),
		map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true}), http.StatusOK)
	t.Run("released grant does not restore earlier write access", func(t *testing.T) {
		edit(t, current, selected.ID, "An architect edits after the grant opens.", http.StatusConflict)
		edit(t, testserver.TourPerson("alice"), official.ID, "Edit before anyone takes the released plan.", http.StatusConflict)
	})
}

// TestAWriteOfAHeldPlanIsJudgedAsItsCall: once a team holds an issue's plan, the check of a write
// to its plan documents answers each writer as the call does, for the plan of the team's own issue
// and for the plan of another issue that it took.
func TestAWriteOfAHeldPlanIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	inserted := []string{"The person deletes this.", "The person rejects this.", "The person accepts this.", "The holder accepts this."}
	text := "The original plan paragraph.\n\n" + strings.Join(inserted, "\n\n")
	official := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "plan.md", text)
	selected := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "workflow.md", "The selected plan.\n\n:::plan_task{#work}\nCarry out the work.\n:::\n")
	notes := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "notes.md", text)
	documents := testserver.RoutedDocuments(t, source.Served)
	suggestions := map[string]string{}
	for index, words := range inserted {
		for _, document := range []model.Artifact{official, notes} {
			mark := fmt.Sprintf("inserted-%d", index)
			apitest.WriteBrowserMark(t, source.Database, documents, document.ID, docs.MarkSpec{
				Kind: docs.MarkSuggestion, ID: mark, Attrs: apitest.BrowserSuggestionAttrs(mark, "user:alice", "insert"),
			}, words)
			suggestions[document.Slug+" "+words] = apitest.CreateThreadComment(t, source.Handler, source.Issue.Key, map[string]any{
				"body": "Add these words.", "anchor": map[string]string{"artifact": document.Slug, "mark_id": mark},
				"suggestion": map[string]string{"replace_with": words},
			}, "alice").ID
		}
	}
	apitest.WantStatus(t, "select the workflow document by version", source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{apitest.GraphTask("work")}}), http.StatusOK)
	holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source workflow",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if workflow.PlanCustody == nil {
		t.Fatalf("no plan task in the source workflow: %+v", workflow)
	}
	apitest.WantStatus(t, "take the source plan", source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon,
		apitest.OutsideTaskTakeBody(holder.Issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK)

	person, architect := source.Class("a person", testserver.TourPerson("alice")), source.Class("the holder's architect", holder.Worker(t, "session-architect"))
	judged := func(name string, as apitest.CredentialClass, route, target string, body map[string]any, want apitest.MatrixWant, taken bool) {
		t.Helper()
		step, call := source.JudgedStep(t, as, route, target, body)
		if step.Verdict != want.Verdict || step.Reason != want.Reason || step.Code != want.Code {
			t.Errorf("%s by %s: the step is %+v, want %s; its call answered %d %s", name, as.Name, step, want, call.Status, call.Body)
			return
		}
		if took := call.Status >= http.StatusOK && call.Status < http.StatusMultipleChoices; took != taken {
			t.Errorf("%s by %s: the call answered %d %s, want it taken: %t", name, as.Name, call.Status, call.Body, taken)
		}
		apitest.RequireStepAsCall(t, name+" by "+as.Name, step, call, want)
	}
	const (
		editRoute, uploadRoute  = "POST /api/v2/artifacts/{id}/edits", "POST /api/v2/issues/{key}/artifacts"
		deleteRoute, stateRoute = "DELETE /api/v2/comments/{id}", "PUT /api/v2/comments/{id}/state"
	)
	addition := map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "One more paragraph."}}}
	forbidden := apitest.WantDenied("RUN_REPORT_FORBIDDEN")
	forbiddenAtCall := apitest.WantRuleAtCallAnswering("RUN_REPORT_FORBIDDEN", http.StatusForbidden)

	judged("a deleted insertion in the plan", person, deleteRoute, suggestions[official.Slug+" "+inserted[0]], nil, forbiddenAtCall, false)
	judged("a deleted insertion in the notes", person, deleteRoute, suggestions[notes.Slug+" "+inserted[0]], nil, apitest.WantRuleAtCall("INVALID_OP"), true)
	rejected, accepted := map[string]any{"state": "rejected"}, map[string]any{"state": "accepted"}
	judged("a rejected insertion in the plan", person, stateRoute, suggestions[official.Slug+" "+inserted[1]], rejected, forbiddenAtCall, false)
	judged("a rejected insertion in the notes", person, stateRoute, suggestions[notes.Slug+" "+inserted[1]], rejected, apitest.WantRuleAtCall("ANCHOR_ORPHANED"), true)
	judged("an accepted suggestion in the plan", person, stateRoute, suggestions[official.Slug+" "+inserted[2]], accepted, forbidden, false)
	judged("an accepted suggestion in the notes", person, stateRoute, suggestions[notes.Slug+" "+inserted[2]], accepted, apitest.WantRuleAtCall("ANCHOR_ORPHANED"), true)
	judged("an accepted suggestion in the plan", architect, stateRoute, suggestions[official.Slug+" "+inserted[3]], accepted, apitest.WantRuleAtCall("ANCHOR_ORPHANED"), true)

	judged("an edit of the plan", person, editRoute, official.ID, addition, forbidden, false)
	judged("an edit of the selected document", person, editRoute, selected.ID, addition, forbidden, false)
	judged("an edit of the notes", person, editRoute, notes.ID, addition, apitest.WantRuleAtCall("TARGET_NOT_FOUND"), true)
	judged("an edit of the plan", architect, editRoute, official.ID, addition, apitest.WantRuleAtCall("TARGET_NOT_FOUND"), true)

	replacement := map[string]any{"name": "plan.md", "content": "A replaced plan.\n", "precondition": apitest.UploadBase(t, source.Handler, official.ID)}
	judged("a replaced plan", person, uploadRoute, source.Issue.Key, replacement, forbidden, false)
	judged("a replaced plan", architect, uploadRoute, source.Issue.Key, replacement, apitest.WantRuleAtCall("PRECONDITION_FAILED"), true)

	empty, written := map[string]any{"name": "plan.md", "content": ""}, map[string]any{"name": "plan.md", "content": "The holder's own plan.\n"}
	judged("a new empty plan", person, uploadRoute, holder.Issue.Key, empty, apitest.WantDenied("ARTIFACT_ROLE_NAME"), false)
	judged("a new plan", person, uploadRoute, holder.Issue.Key, written, forbidden, false)
	judged("a new empty document", person, uploadRoute, holder.Issue.Key, map[string]any{"name": "notes.md", "content": ""}, apitest.WantAllowed(), true)
	judged("a new plan", architect, uploadRoute, holder.Issue.Key, written, apitest.WantRuleAtCall("INVALID_MARKDOWN"), true)
}
