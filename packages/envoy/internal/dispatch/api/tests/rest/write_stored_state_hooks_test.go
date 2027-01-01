//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestAFoldBesideDesignGatesIsRefused: a fold that also sends design gates is refused for the gates
// beside it, whether or not the gates alone would be refused.
func TestAFoldBesideDesignGatesIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	session := rig.Class("a session", rig.Worker(t, "session-folds"))
	gate := map[string]any{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document}
	for name, gates := range map[string][]any{"gates the write takes": {gate}, "gates that name one step twice": {gate, gate}} {
		t.Run(name, func(t *testing.T) {
			call := rig.SendTo(t, session, "PATCH /api/v2/issues/{key}", rig.Issue.Key, map[string]any{
				"status": "done", "folded_into": core.LegionProjectOfForTest(rig.Issue.Key) + "-99999", "fold_reason": "Another issue carries the work.",
				"expected_sequence": 1, "design_gates": gates,
			})
			apitest.RequireCall(t, name, call, apitest.CallRefused("INVALID_ISSUE"))
			if !strings.Contains(call.Body, "design_gates") {
				t.Errorf("the fold answered %s, want words that name design_gates", call.Body)
			}
		})
	}
}

func TestAReopenThatReadsWhatANewerBuildWrote(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	browser, session := rig.Class(t, "browser"), rig.Class(t, "person-broker")
	newer := apitest.CallAnswers(http.StatusConflict, "DOC_NEWER_CONTENT")
	for _, row := range []struct {
		name                       string
		approved, requested, newer bool
		want                       apitest.CallWant
	}{
		{name: "an approved document that a newer build then wrote", approved: true, newer: true, want: newer},
		{name: "a document whose approval is asked for, that a newer build then wrote", requested: true, newer: true, want: newer},
		{name: "an approved document that this build then wrote", approved: true, want: apitest.CallTaken()},
		{name: "a document that a newer build wrote and nobody approved", newer: true, want: apitest.CallTaken()},
	} {
		var key string
		serve := func(what string, class apitest.CredentialClass, method, path string, body any, status int) *httptest.ResponseRecorder {
			t.Helper()
			response := rig.Serve(class.Request(t, method, path, body))
			apitest.RequireTaken(t, row.name+": "+what, response, status)
			return response
		}
		issue := apitest.CreatedIssue(t, row.name, serve("file the issue", browser, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.BrokerTestProject, "title": row.name, "spec": "The first text.\n", "force": true}, http.StatusCreated))
		key = issue.Key
		if row.approved {
			serve("approve its document", browser, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews",
				map[string]any{"state": "approved"}, http.StatusCreated)
		}
		if row.requested {
			serve("ask for its document's approval", session, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
				map[string]any{"summary": "The first text is ready."}, http.StatusCreated)
		}
		serve("close it", browser, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, http.StatusOK)
		apitest.InsertDeclaredVersion(t, rig.Database, issue.PrimaryArtifactID, 2, "The second text.\n", apitest.DeclaredVariant{Name: row.name, Unknown: row.newer})
		apitest.RequireCall(t, row.name, rig.MakeCall(t, session, "dispatch_issue_update", map[string]any{"issue": key, "status": "todo"}, nil), row.want)
	}
}

func TestAnApprovalBesideAPlanThatANewerBuildWrote(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		newer bool
		want  apitest.CallWant
	}{
		{name: "a plan that a newer build wrote", newer: true, want: apitest.CallAnswers(http.StatusConflict, "DOC_NEWER_CONTENT")},
		{name: "a plan that this build wrote", want: apitest.CallTaken()},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			apitest.SeedExec(t, rig.Database, "the spec's approval gate", `update projects set gated_steps = $2 where key = $1`,
				core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
			plan := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "workflow.md", "The selected plan.\n\n:::plan_task{#work}\nCarry out the work.\n:::\n")
			notes := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "notes.md", "Notes that a person approves.")
			apitest.WantStatus(t, "select the plan", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
				map[string]any{"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
					"tasks": []map[string]any{apitest.GraphTask("work")}}), http.StatusOK)
			if row.newer {
				apitest.SeedExec(t, rig.Database, "the plan as a newer build wrote it", `update artifact_versions set markdown = markdown || $2 where artifact_id = $1 and number = 1`,
					plan.ID, apitest.DeclaredNewerElement)
			}
			call := rig.SendTo(t, rig.Class("a session", rig.Worker(t, "session-asks")), "POST /api/v2/artifacts/{id}/approval-requests", notes.ID,
				map[string]any{"summary": "The notes are ready."})
			apitest.RequireCall(t, row.name, call, row.want)
		})
	}
}
