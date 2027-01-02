//go:build testhooks

package plain_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func planSizeMarkdown(issue, slug string) string {
	long := strings.Repeat("The task says one thing. ", 24)
	need := func(id string) string { return "dispatch://" + issue + "/artifact/" + slug + "#b-" + id }
	return ":::plan_task{#t1}\n" + long + "\n:::\n\n" +
		":::plan_task{#t2 needs=\"" + need("t1") + "\"}\nTest it.\n:::\n\n" +
		":::plan_task{#t3 needs=\"" + need("t2") + "\"}\n" + long + "\n:::\n"
}

func requirePlanSize(t *testing.T, what string, size *displaymodel.PlanSize, want *displaymodel.PlanSize) {
	t.Helper()
	if size == nil {
		t.Fatalf("%s: advice has no plan_size, want the tasks' tokens and a cut", what)
	}
	if len(size.Tasks) != 3 || size.Tasks[0].ID != "t1" || size.Tasks[1].ID != "t2" || size.Tasks[2].ID != "t3" {
		t.Fatalf("%s: plan_size tasks = %#v, want t1, t2 and t3", what, size.Tasks)
	}
	cut := size.Cut
	if cut == nil || cut.Needs != 1 || !cut.Proved ||
		strings.Join(cut.A.Tasks, " ") != "t1 t2" || strings.Join(cut.B.Tasks, " ") != "t3" ||
		cut.A.Tokens+cut.B.Tokens != size.Tokens {
		t.Fatalf("%s: plan_size = %#v cut %#v, want A = t1 t2 and B = t3 across one need", what, size, cut)
	}
	if !reflect.DeepEqual(size, want) {
		t.Fatalf("%s: plan_size = %#v, want %#v, the size of the stored text", what, size, want)
	}
}

func TestWriteAdviceShowsPlanTaskTokensAndACutOnAPlanSave(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "PLANS")
	spec := "# Plans\n"
	issue := testserver.CreateAdviceIssue(t, handler, "PLANS", "Plan sizes", &spec)

	notes := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": planSizeMarkdown(issue.Key, "notes-md"),
	}, "alice")
	if notes.Code != http.StatusCreated {
		t.Fatalf("notes upload: status=%d body=%s, want 201", notes.Code, notes.Body.String())
	}
	if advice := testserver.AdviceFromResponse(t, notes.Code, notes.Body.String()); advice.PlanSize != nil {
		t.Fatalf("notes upload advice = %#v, want no plan_size: notes.md is not the issue's plan", advice.PlanSize)
	}

	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "plan.md", "content": planSizeMarkdown(issue.Key, "plan-md"),
	}, "alice")
	if uploaded.Code != notes.Code {
		t.Fatalf("plan upload: status=%d body=%s, want %d as for any other document", uploaded.Code, uploaded.Body.String(), notes.Code)
	}
	advice := testserver.AdviceFromResponse(t, uploaded.Code, uploaded.Body.String())
	if advice.IssueStatus != "triage" {
		t.Fatalf("plan upload status = %q, want triage", advice.IssueStatus)
	}
	testserver.NewTourContractOf(t, core.ApiV1ForTest).Hold(t, testserver.TableRoute(t, "POST /api/v1/issues/{key}/artifacts"), uploaded)
	plan := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded).Artifact.ID
	stored := documentkit.PlanSizeFor(issue.Key+"/plan-md", nil, testserver.DocumentMarkdown(t, handler, plan))
	requirePlanSize(t, "plan upload", advice.PlanSize, stored)

	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+plan+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Test it.", "with": "Test it against every plan of the study."}},
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("plan edit: status=%d body=%s, want 200", edited.Code, edited.Body.String())
	}
	testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "POST /api/v2/artifacts/{id}/edits"), edited)
	editAdvice := testserver.AdviceFromResponse(t, edited.Code, edited.Body.String())
	restored := documentkit.PlanSizeFor(issue.Key+"/plan-md", nil, testserver.DocumentMarkdown(t, handler, plan))
	requirePlanSize(t, "plan edit", editAdvice.PlanSize, restored)
	if editAdvice.PlanSize.Tasks[1].Tokens <= advice.PlanSize.Tasks[1].Tokens {
		t.Fatalf("plan edit t2 = %d tokens, want more than the %d before the edit", editAdvice.PlanSize.Tasks[1].Tokens, advice.PlanSize.Tasks[1].Tokens)
	}
}
