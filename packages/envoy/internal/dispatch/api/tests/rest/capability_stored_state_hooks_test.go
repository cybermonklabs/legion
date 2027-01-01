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

// TestAFoldBesideDesignGatesIsJudgedAsItsCall: the check of a fold that also sends design gates denies
// it for the reason its call answers, whether or not the gates alone would be refused.
func TestAFoldBesideDesignGatesIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	session := rig.Class("a session", rig.Worker(t, "session-folds"))
	gate := map[string]any{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document}
	for name, gates := range map[string][]any{"gates the write takes": {gate}, "gates that name one step twice": {gate, gate}} {
		t.Run(name, func(t *testing.T) {
			step, call := rig.JudgedStep(t, session, "PATCH /api/v2/issues/{key}", rig.Issue.Key, map[string]any{
				"status": "done", "folded_into": core.LegionProjectOfForTest(rig.Issue.Key) + "-99999", "fold_reason": "Another issue carries the work.",
				"expected_sequence": 1, "design_gates": gates,
			})
			want := apitest.WantDenied("INVALID_ISSUE")
			if step.Verdict != want.Verdict || step.Code != want.Code || !strings.Contains(step.Message, "design_gates") {
				t.Fatalf("the step is %+v, want %s for the gates beside the fold; its call answered %d %s", step, want, call.Status, call.Body)
			}
			apitest.RequireStepAsCall(t, name, step, call, want)
		})
	}
}

func TestAReopenThatReadsWhatANewerBuildWroteIsDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	browser, session := rig.Class(t, "browser"), rig.Class(t, "person-broker")
	newer := apitest.MatrixWant{Verdict: "at-call", Reason: "RULE_AT_CALL", Code: "DOC_NEWER_CONTENT", Status: http.StatusConflict}
	for _, row := range []struct {
		name                       string
		approved, requested, newer bool
		want                       apitest.MatrixWant
	}{
		{name: "an approved document that a newer build then wrote", approved: true, newer: true, want: newer},
		{name: "a document whose approval is asked for, that a newer build then wrote", requested: true, newer: true, want: newer},
		{name: "an approved document that this build then wrote", approved: true, want: apitest.WantAllowed()},
		{name: "a document that a newer build wrote and nobody approved", newer: true, want: apitest.WantAllowed()},
	} {
		var key string
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			serve := func(what string, class apitest.CredentialClass, method, path string, body any, status int) *httptest.ResponseRecorder {
				t.Helper()
				response := twin.Serve(class.Request(t, method, path, body))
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
			apitest.InsertDeclaredVersion(t, twin.Database, issue.PrimaryArtifactID, 2, "The second text.\n", apitest.DeclaredVariant{Name: row.name, Unknown: row.newer})
		}
		targets, policy := map[string]string{"issue": key}, map[string]any{"status": "todo"}
		step := apitest.OneStep(t, row.name, rig.Ask(t, session, "dispatch_issue_update", targets, policy).Answer)
		if step.Verdict != row.want.Verdict || step.Reason != row.want.Reason || step.Code != row.want.Code {
			t.Errorf("%s: the check answered %+v, want %s", row.name, step, row.want)
		}
		apitest.RequireStepAsCall(t, row.name, step, rig.MakeCall(t, session, "dispatch_issue_update", callArguments(targets, policy), nil), row.want)
	}
}

func TestAnApprovalBesideAPlanThatANewerBuildWroteIsDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		newer bool
		want  apitest.MatrixWant
	}{
		{name: "a plan that a newer build wrote", newer: true, want: apitest.WantRuleAtCallAnswering("DOC_NEWER_CONTENT", http.StatusConflict)},
		{name: "a plan that this build wrote", want: apitest.WantAllowed()},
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
			step, call := rig.JudgedStep(t, rig.Class("a session", rig.Worker(t, "session-asks")), "POST /api/v2/artifacts/{id}/approval-requests", notes.ID,
				map[string]any{"summary": "The notes are ready."})
			if step.Verdict != row.want.Verdict || step.Reason != row.want.Reason || step.Code != row.want.Code {
				t.Fatalf("the step is %+v, want %s; its call answered %d %s", step, row.want, call.Status, call.Body)
			}
			apitest.RequireStepAsCall(t, row.name, step, call, row.want)
		})
	}
}
