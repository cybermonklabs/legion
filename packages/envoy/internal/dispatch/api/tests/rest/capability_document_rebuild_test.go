//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

// No tool declares a rebuild, so each step is planned here and not by a command.
func TestTheStepOfADocumentsEditJudgesARebuildAndANameAsTheirCalls(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	plan := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", "The standing plan.").ID
	notes := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "notes.md", "Separate notes.").ID
	deleted := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "deleted.md", "Deleted notes.").ID
	apitest.MarkDeleted(t, rig.Database, deleted, 1)
	closing := rig.RouteTour.Issue(t).Key
	closed := testserver.UploadIssueDocument(t, rig.Handler, closing, "closed.md", "The closed issue's notes.").ID
	apitest.CloseIssue(t, rig.Handler, closing)
	testserver.SeedMember(t, rig.Database, rig.Served.Deps, apitest.AccessRestricted, "restricted", core.LegionProjectOfForTest(rig.Issue.Key))
	testserver.SeedMember(t, rig.Database, rig.Served.Deps, apitest.UnlistedPerson, "restricted", "")
	testserver.ActivateTaskTeam(t, rig)

	routes := api.ServerRoutesForTest(rig.Served)
	index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Method+" "+route.Pattern == "POST /api/v2/artifacts/{id}/edits"
	})
	if index < 0 {
		t.Fatal("the table mounts no POST /api/v2/artifacts/{id}/edits")
	}
	route := routes[index]
	person := func(login string) func(r *http.Request) {
		return func(r *http.Request) { r.Header.Set("X-Dispatch-User", login) }
	}
	agent := func(r *http.Request) { r.Header.Set("Authorization", "Bearer agent-token") }
	judged := func(t *testing.T, document, body string, present func(*http.Request)) core.CapabilityStepAnswerForTest {
		t.Helper()
		ctx := t.Context()
		var capability *http.Request
		asked := httptest.NewRequest(http.MethodPost, apitest.CapabilityChecksPath, nil)
		present(asked)
		api.WithAPIVersionForTest(core.ApiV2ForTest, func(_ http.ResponseWriter, r *http.Request) { capability = r })(httptest.NewRecorder(), asked)
		tx, err := rig.Database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatalf("begin the check's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		caller, err := testserver.CheckCaller(rig.Served, asked)
		if err == nil {
			caller, err = core.RuleCallerWithViewerForTest(caller, ctx, tx)
		}
		if err != nil {
			t.Fatalf("resolve the caller: %v", err)
		}
		step := *requestkit.NewPlannedStepForTest(requestkit.PlannedStepFieldsForTest{Route: &route, Path: route.Pattern,
			Values: core.StepPathForTest{"id": document}, Body: []byte(body)})
		verdict, err := api.ServerJudgeStepForTest(rig.Served, ctx, tx, capability, caller, step,
			core.JudgedRouteJudgeOfForTest(core.JudgedRoutesForTest[route.Method+" "+route.Pattern]))
		if err != nil {
			t.Fatalf("judge the step: %v", err)
		}
		return verdict
	}
	const bare, text = `{"rebuild":{}}`, `{"rebuild":{"markdown":"# Rebuilt"}}`
	for _, row := range []struct {
		name, document, body string
		present              func(*http.Request)
		verdict, code        string
		call                 string
	}{
		{"a rebuild", notes, bare, person("alice"), "at-call", "DOCUMENT_LOADS", "DOCUMENT_LOADS"},
		{"a rebuild with markdown", notes, text, person("alice"), "at-call", "DOCUMENT_LOADS", "DOCUMENT_LOADS"},
		{"a rebuild by a restricted member whom the project names", notes, text, person(apitest.AccessRestricted), "at-call", "DOCUMENT_LOADS", "DOCUMENT_LOADS"},
		{"a rebuild by a restricted member whom the project does not name", notes, bare, person(apitest.UnlistedPerson), "at-call", "", "ARTIFACT_NOT_FOUND"},
		{"a rebuild by an agent", notes, bare, agent, "denied", "OAUTH_SCOPE_REQUIRED", "OAUTH_SCOPE_REQUIRED"},
		{"a rebuild beside an edit", notes, `{"rebuild":{},"ops":[]}`, person("alice"), "at-call", "INVALID_INPUT", "INVALID_INPUT"},
		{"a rebuild of a deleted document", deleted, bare, person("alice"), "denied", "ARTIFACT_DELETED", "ARTIFACT_DELETED"},
		{"a rebuild of a closed issue's document", closed, bare, person("alice"), "at-call", "DOCUMENT_LOADS", "DOCUMENT_LOADS"},
		{"a rebuild of a closed issue's document with markdown", closed, text, person("alice"), "denied", "ISSUE_CLOSED", "DOCUMENT_LOADS"},
		{"a rebuild of a held plan", plan, bare, person("alice"), "at-call", "DOCUMENT_LOADS", "DOCUMENT_LOADS"},
		{"a rebuild of a held plan with markdown", plan, text, person("alice"), "denied", "RUN_REPORT_FORBIDDEN", "RUN_REPORT_FORBIDDEN"},
		{"a name", notes, `{"summary":"As it was approved"}`, person("alice"), "at-call", "TARGET_NOT_FOUND", ""},
		{"a name by a restricted member whom the project names", notes, `{"summary":"As it was read"}`, person(apitest.AccessRestricted), "at-call", "TARGET_NOT_FOUND", ""},
		{"a name of a closed issue's document", closed, `{"summary":"As it was approved"}`, person("alice"), "denied", "ISSUE_CLOSED", "ISSUE_CLOSED"},
		{"a name of a held plan", plan, `{"summary":"As it was approved"}`, person("alice"), "denied", "RUN_REPORT_FORBIDDEN", "RUN_REPORT_FORBIDDEN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if verdict := judged(t, row.document, row.body, row.present); verdict.Verdict != row.verdict || verdict.Code != row.code {
				t.Errorf("the step is %+v, want %s %s", verdict, row.verdict, row.code)
			}
			sent := httptest.NewRequest(http.MethodPost, "/api/v2/artifacts/"+row.document+"/edits", strings.NewReader(row.body))
			sent.Header.Set("Content-Type", "application/json")
			row.present(sent)
			if err := rig.Docs.Evict(t.Context(), row.document); err != nil {
				t.Fatalf("evict the document: %v", err)
			}
			answer := rig.Serve(sent)
			if code := apitest.GateRefusalOf(answer).Code; code != row.call {
				t.Errorf("the call answers %d %s, want %q", answer.Code, answer.Body.String(), row.call)
			}
		})
	}
}
