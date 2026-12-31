//go:build testhooks

package rest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

const (
	matrixDocuments        = "MXDOC"
	matrixDocumentsPrivate = "MXDOCP"
)

const (
	matrixDocumentsOpen = iota + 1
	matrixDocumentsClosed
	matrixDocumentsSpecRoot
	matrixDocumentsBrokenSpec
	matrixDocumentsHiddenDefinition
)

func matrixDocumentIssue(number int) string {
	return matrixDocuments + "-" + strconv.Itoa(number)
}

const (
	matrixEdited               = "edited.md"
	matrixRetired              = "retired.md"
	matrixRetiredDecision      = "decisions.md"
	matrixAttachment           = "attachment.txt"
	matrixApproved             = "approved.md"
	matrixApprovedByActor      = "approved-by-an-actor.md"
	matrixApprovedAtInputBound = "approved-at-input-bound.md"
	matrixWaiting              = "waiting.md"
	matrixPlan                 = "plan.md"
	matrixUntouched            = "untouched.md"
	matrixWritten              = "written.md"
	matrixMarked               = "marked.md"
	matrixClosedDocument       = "closed.md"
	matrixProjectDocument      = "project.md"
	matrixPrivateDocument      = "private.md"
)

func matrixDocumentOf(owner, name string) map[string]string {
	return map[string]string{"artifact": fmt.Sprintf(
		`select id::text from artifacts where coalesce(issue_key, project_key) = '%s' and slug = '%s'`, owner, model.ArtifactSlug(name))}
}

func matrixDocument(name string) map[string]string {
	return matrixDocumentOf(matrixDocumentIssue(matrixDocumentsOpen), name)
}

func matrixSpecOf(key string) map[string]string {
	return map[string]string{"artifact": fmt.Sprintf(`select id::text from artifacts where issue_key = '%s' and is_primary`, key)}
}

const matrixWaitingSummary = "The matrix's first summary of what the human approves."

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "documents",
	private: matrixDocumentsPrivate,
	public:  matrixDocuments,
	options: func(*testing.T) testserver.TestServerOptions {
		return testserver.TestServerOptions{SpecRoots: matrixDocumentIssue(matrixDocumentsSpecRoot) + "," + matrixDocumentsPrivate + "-1"}
	},
	fill:  fillCapabilityMatrixDocuments,
	cases: capabilityMatrixDocumentsCases,
	tests: []func(*testing.T){TestCapabilityMatrixDocuments1, TestCapabilityMatrixDocuments2, TestCapabilityMatrixDocuments3, TestCapabilityMatrixDocuments4},
})

func TestCapabilityMatrixDocuments1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "documents")
	t.Parallel()
	runCapabilityMatrix(t, "documents")
}

func TestCapabilityMatrixDocuments2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "documents")
	t.Parallel()
	runCapabilityMatrix(t, "documents")
}

func TestCapabilityMatrixDocuments3(t *testing.T) {
	fillCapabilityMatrixAlone(t, "documents")
	t.Parallel()
	runCapabilityMatrix(t, "documents")
}

func TestCapabilityMatrixDocuments4(t *testing.T) {
	fillCapabilityMatrixAlone(t, "documents")
	t.Parallel()
	runCapabilityMatrix(t, "documents")
}

func TestCapabilityApprovalRefusalWithholdsHiddenDefinition(t *testing.T) {
	fillCapabilityMatrixAlone(t, "documents")
	t.Parallel()
	for _, reader := range []struct {
		class string
		sees  bool
	}{{"browser", true}, {"person-broker", false}, {"writing-personal", false}} {
		t.Run(reader.class, func(t *testing.T) {
			rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["documents"], reader.class)
			var artifactID string
			if err := rig.Check.Database.Pool.QueryRow(t.Context(), matrixSpecOf(matrixDocumentIssue(matrixDocumentsHiddenDefinition))["artifact"]).Scan(&artifactID); err != nil {
				t.Fatal(err)
			}
			targets := map[string]string{"artifact": artifactID}
			policy := map[string]any{"summary": "Approve this definition."}
			step := apitest.OneStep(t, "the approval request", rig.Ask(t, rig.class, "dispatch_request_approval", targets, policy).Answer)
			if step.Method != http.MethodPost || step.Route != "/api/v2/artifacts/{id}/approval-requests" ||
				step.Path != "/api/v2/artifacts/"+artifactID+"/approval-requests" ||
				step.Verdict != "denied" || step.Code != "SPEC_FORM" || step.Reason != "" {
				t.Fatalf("the approval request answered %+v, want its route denied SPEC_FORM", step)
			}
			call := rig.MakeCall(t, rig.class, "dispatch_request_approval", callArguments(targets, policy), nil)
			apitest.RequireStepAsCall(t, "the approval request", step, call, apitest.WantDenied("SPEC_FORM"))
			if call.Status != http.StatusConflict {
				t.Fatalf("the approval request answered %d %s, want 409 SPEC_FORM", call.Status, call.Body)
			}
			var refusal core.SpecFormErrorForTest
			if err := json.Unmarshal([]byte(call.Body), &refusal); err != nil {
				t.Fatal(err)
			}
			root := matrixDocumentsPrivate + "-1"
			if refusal.FindingsTotal != 1 || len(refusal.Findings) != 1 {
				t.Fatalf("the approval request's findings are %+v, total %d; want one retained finding", refusal.Findings, refusal.FindingsTotal)
			}
			finding := refusal.Findings[0]
			if finding.Document != "spec.md" || finding.ArtifactID != artifactID || finding.Version != 1 ||
				finding.Node != "gale" || finding.Kind != specform.KindDefinition || finding.Rule != "term-second-definition" ||
				finding.Excerpt != "A light wind." {
				t.Errorf("the approval request's finding is %+v, want the requested document's second definition of gale", finding)
			}
			for _, hidden := range []string{root, "terms.md"} {
				if strings.Contains(step.Message, hidden) != reader.sees || strings.Contains(call.Body, hidden) != reader.sees {
					t.Errorf("the approval request's step %+v and body %s name %q contrary to reader visibility %t", step, call.Body, hidden, reader.sees)
				}
			}
		})
	}
}

func fillCapabilityMatrixDocuments(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixDocuments, matrixDocumentsPrivate} {
		apitest.RequireTaken(t, "create project "+project, fill.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	ids := map[string]string{}
	broken := testserver.FormFaults[0]
	for number, issue := range []map[string]any{
		matrixDocumentsOpen:       {"title": "An open issue whose documents the matrix writes", "spec": "# Spec\n\nThe spec of the matrix's documents.\n"},
		matrixDocumentsClosed:     {"title": "A closed issue with a document"},
		matrixDocumentsSpecRoot:   {"title": "The root of the matrix's Spec", "spec": "# The Spec\n\nThe design of the matrix.\n"},
		matrixDocumentsBrokenSpec: {"title": "A spec that breaks the form", "spec": broken.Document(broken.Broken), "parent": matrixDocumentIssue(matrixDocumentsSpecRoot)},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixDocuments, true
		created := apitest.CreatedIssue(t, "file "+matrixDocumentIssue(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", issue))
		if created.Key != matrixDocumentIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixDocumentIssue(number))
		}
		if created.PrimaryArtifactID != "" {
			ids["the spec of "+created.Key] = created.PrimaryArtifactID
		}
	}
	private := apitest.CreatedIssue(t, "file the private issue", fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixDocumentsPrivate, "title": "Private documents", "force": true,
	}))
	document := func(owner, name, content string) string {
		body := map[string]any{"name": name}
		if content != "" {
			body["content"] = content
		}
		response := fill.AsPerson(t, http.MethodPost, owner+"/artifacts", body)
		apitest.RequireTaken(t, "make "+name+" of "+owner, response, http.StatusCreated)
		return apitest.DecodeBody[apitest.UploadedArtifact](t, response).Artifact.ID
	}
	open := "/api/v1/issues/" + matrixDocumentIssue(matrixDocumentsOpen)
	for _, made := range []struct{ name, content string }{
		{matrixEdited, "# Edited\n\nalpha bravo charlie\n"},
		{matrixRetired, "# Retired\n\nWords the retirement keeps.\n"},
		{"decisions-draft.md", "# Decisions\n\nWords an earlier build's decisions document held.\n"},
		{matrixApproved, "# Approved\n\nWhat the matrix asks the human to approve.\n"},
		{matrixApprovedByActor, "# Approved by an actor\n\nWhat a session asks the human to approve.\n"},
		{matrixApprovedAtInputBound, "# Summary boundary\n\nThe summary reaches exactly 1,000 UTF-16 units.\n"},
		{matrixWaiting, "# Waiting\n\nWhat the human reads now.\n"},
		{matrixPlan, "# Plan\n\nThe matrix's plan.\n"},
		{matrixUntouched, ""},
		{matrixWritten, "# Written\n\nWords somebody wrote.\n"},
		{matrixMarked, "# Marked\n\nWords an earlier build's delete marked.\n"},
	} {
		ids[made.name] = document(open, made.name, made.content)
	}
	ids[matrixRetiredDecision] = ids["decisions-draft.md"]
	ids[matrixAttachment] = apitest.SeedRoleDocumentAsFile(t, fill.database.Pool, matrixDocumentIssue(matrixDocumentsOpen),
		matrixAttachment, "file", "text/plain", []byte("A file the matrix names.\n"))
	closed := "/api/v1/issues/" + matrixDocumentIssue(matrixDocumentsClosed)
	ids[matrixClosedDocument] = document(closed, matrixClosedDocument, "# Closed\n\nWords of a closed issue.\n")
	ids["the closed issue's "+matrixPlan] = document(closed, matrixPlan, "# Plan\n\nThe closed issue's plan.\n")
	ids[matrixProjectDocument] = document("/api/v1/projects/"+matrixDocuments, matrixProjectDocument, "# Project\n\nThe project's own words.\n")
	ids[matrixPrivateDocument] = document("/api/v1/issues/"+private.Key, matrixPrivateDocument, "# Private\n\nWords of a private project.\n")
	ids["the hidden terms"] = document("/api/v1/issues/"+private.Key, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
	hiddenDefinition := apitest.CreatedIssue(t, "file the spec under the private root", fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixDocuments, "title": "Defines a term of the private root", "force": true, "parent": private.Key,
		"spec": apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind.")),
	}))
	if hiddenDefinition.Key != matrixDocumentIssue(matrixDocumentsHiddenDefinition) {
		return fmt.Errorf("filed %s, want %s", hiddenDefinition.Key, matrixDocumentIssue(matrixDocumentsHiddenDefinition))
	}
	ids["the spec under the private root"] = hiddenDefinition.PrimaryArtifactID
	settled := make([]string, 0, len(ids))
	for _, id := range ids {
		settled = append(settled, id)
	}
	testserver.AwaitSettled(t, fill.database, settled...)
	apitest.RequireTaken(t, "approve the hidden terms", fill.AsPerson(t, http.MethodPost, "/api/v1/artifacts/"+ids["the hidden terms"]+"/reviews",
		map[string]any{"state": "approved"}), http.StatusCreated)

	apitest.RequireTaken(t, "request the approval of "+matrixWaiting, fill.AsPerson(t, http.MethodPost, "/api/v1/artifacts/"+ids[matrixWaiting]+"/approval-requests",
		map[string]any{"summary": matrixWaitingSummary}), http.StatusCreated)
	apitest.MarkDeleted(t, fill.database, ids[matrixMarked], 1)
	if err := fill.Exec("the decisions document an earlier build made", `update artifacts set slug = 'decisions-md', name = $2 where id = $1::uuid`,
		ids[matrixRetiredDecision], matrixRetiredDecision); err != nil {
		return err
	}
	apitest.RetireTestDocument(t, fill.database, ids[matrixRetired])
	apitest.RetireTestDocument(t, fill.database, ids[matrixRetiredDecision])
	apitest.RequireTaken(t, "close "+matrixDocumentIssue(matrixDocumentsClosed), fill.AsPerson(t, http.MethodPatch, closed, map[string]any{"status": "done"}), http.StatusOK)

	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixDocumentsPrivate, apitest.BrokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixDocumentsPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	if err := tx.Commit(fill.ctx); err != nil {
		return err
	}
	for _, each := range capabilityMatrixDocumentsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s on %s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

var matrixPersonScopeRequired = map[string]apitest.MatrixWant{
	"project-scoped": apitest.WantDenied("OAUTH_SCOPE_REQUIRED"), "service-broker": apitest.WantDenied("OAUTH_SCOPE_REQUIRED"),
	"shared-agent": apitest.WantDenied("OAUTH_SCOPE_REQUIRED"), "service-token": apitest.WantDenied("OAUTH_SCOPE_REQUIRED"),
}

func matrixRemovalWant(want func(apitest.CredentialClass) apitest.MatrixWant) func(apitest.CredentialClass) apitest.MatrixWant {
	return func(class apitest.CredentialClass) apitest.MatrixWant {
		if refusal, refused := matrixPersonScopeRequired[class.Name]; refused {
			return refusal
		}
		return want(class)
	}
}

func matrixPrivateDocumentWant(reader apitest.MatrixWant) func(apitest.CredentialClass) apitest.MatrixWant {
	return matrixIssuesWant(wantTargetNotReadable(), map[string]apitest.MatrixWant{"browser": reader, "project-scoped": apitest.WantDenied("PROJECT_SCOPE")})
}

var matrixEditOps = []any{map[string]any{"op": "insert", "after": "end", "markdown": "A paragraph the matrix adds."}}

var capabilityMatrixDocumentsCases = []capabilityMatrixCase{
	{tool: "dispatch_doc_edit", state: "anchored-in-the-live-document",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_doc_edit", state: "removing-a-block-under-no-precondition",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": []any{map[string]any{"op": "delete", "block": "matrix-no-such-block"}}},
		want: matrixIssuesWant(apitest.WantRuleAtCall("EDIT_PRECONDITION_REQUIRED"), nil)},
	{tool: "dispatch_doc_edit", state: "under-a-precondition",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{"document": "sha256:the-matrix-read-another"}},
		want: matrixIssuesWant(apitest.WantRuleAtCall("PRECONDITION_FAILED"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-no-token",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{}},
		want: matrixIssuesWant(apitest.WantRuleAtCall("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-a-blank-token",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{"document": ""}},
		want: matrixIssuesWant(apitest.WantDenied("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-a-document-and-blocks",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps,
			"precondition": map[string]any{"document": matrixStaleToken, "blocks": []any{map[string]any{"id": "b1", "token": matrixStaleToken}}}},
		want: matrixIssuesWant(apitest.WantDenied("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-a-block-twice",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps,
			"precondition": map[string]any{"blocks": []any{map[string]any{"id": "b1", "token": matrixStaleToken}, map[string]any{"id": "b1", "token": matrixStaleToken}}}},
		want: matrixIssuesWant(apitest.WantDenied("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "table-edit-under-a-precondition-naming-a-document-and-blocks",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": []any{map[string]any{"op": "delete_row", "block": "matrix-no-such-table", "index": 99}},
			"precondition": map[string]any{"document": matrixStaleToken, "blocks": []any{map[string]any{"id": "b1", "token": matrixStaleToken}}}},
		want: matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_doc_edit", state: "replace-naming-no-with",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha"}}},
		withheld: map[string]any{"ops": matrixEditOps}, want: matrixIssuesWant(apitest.WantRuleAtCall("REPLACE_FIELDS"), nil)},
	{tool: "dispatch_doc_edit", state: "replace-carrying-markdown-for-with",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha", "markdown": "beta"}}},
		want:       matrixIssuesWant(apitest.WantDenied("REPLACE_FIELDS"), nil),
		restricted: matrixBodyBeforeTheTarget("REPLACE_FIELDS")},
	{tool: "dispatch_doc_edit", state: "deleted",
		lookup: matrixDocument(matrixMarked), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_doc_edit", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixClosedDocument), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_doc_edit", state: "retired",
		lookup: matrixDocument(matrixRetired), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.WantDenied("DOCUMENT_RETIRED"), nil)},
	{tool: "dispatch_doc_edit", state: "retired-decisions",
		lookup: matrixDocument(matrixRetiredDecision), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.WantDenied("DECISIONS_ARE_NODES"), nil)},
	{tool: "dispatch_doc_edit", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.WantDenied("NOT_DOCUMENT"), nil)},
	{tool: "dispatch_doc_edit", state: "actor-of-another-session",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps, "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"), matrixProvingSession)},
	{tool: "dispatch_doc_edit", state: "private-project",
		lookup: matrixPrivateProjectDocument, policy: map[string]any{"ops": matrixEditOps},
		want: matrixPrivateDocumentWant(apitest.WantRuleAtCall("TARGET_NOT_FOUND"))},

	{tool: "dispatch_request_approval", state: "opens-a-request",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": "The matrix asks the human to approve this."},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_request_approval", state: "summary-at-the-input-bound",
		lookup: matrixDocument(matrixApprovedAtInputBound), policy: map[string]any{"summary": strings.Repeat("x", 998) + "\U0001F600"},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_request_approval", state: "summary-past-the-input-bound",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": strings.Repeat("x", 999) + "\U0001F600"},
		want: matrixIssuesWant(apitest.WantDenied("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "raw-summary-past-the-input-bound",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": strings.Repeat("\r\n", 500) + "x"},
		want: matrixIssuesWant(apitest.WantDenied("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "blank-summary-past-the-input-bound",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": strings.Repeat(" ", 1001)},
		want: matrixIssuesWant(apitest.WantDenied("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "blank-summary",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": "   "},
		want: matrixIssuesWant(apitest.WantDenied("SUMMARY_INPUT"), nil)},
	{tool: "dispatch_request_approval", state: "summary-past-the-bound",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": strings.Repeat("a", contracts.DispatchEventBodyMax+1)},
		want: matrixIssuesWant(apitest.WantDenied("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "deleted",
		lookup: matrixDocument(matrixMarked), policy: map[string]any{"summary": "A deleted document's approval."},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_request_approval", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixClosedDocument), policy: map[string]any{"summary": "A closed issue's approval."},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_request_approval", state: "a-plan",
		lookup: matrixDocument(matrixPlan), policy: map[string]any{"summary": "A plan's approval."},
		want: matrixIssuesWant(apitest.WantDenied("PLAN_APPROVED_BY_REVIEW"), nil)},
	{tool: "dispatch_request_approval", state: "verification-beside-no-spec",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"summary": "Approve it with its Verification.", "include_verification": true},
		want: matrixIssuesWant(apitest.WantDenied("NOT_SPEC_DOCUMENT"), nil)},
	{tool: "dispatch_request_approval", state: "spec-with-no-verification",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsOpen)), policy: map[string]any{"summary": "Approve the spec with its Verification.", "include_verification": true},
		want: matrixIssuesWant(apitest.WantDenied("NO_VERIFICATION_DOCUMENT"), nil)},
	{tool: "dispatch_request_approval", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment), policy: map[string]any{"summary": "A file's approval."},
		want: matrixIssuesWant(apitest.WantDenied("NOT_DOCUMENT"), nil)},
	{tool: "dispatch_request_approval", state: "waits-on-the-human",
		lookup: matrixDocument(matrixWaiting), policy: map[string]any{"summary": "Another summary of what the human approves."},
		want: matrixIssuesWant(apitest.WantDenied("APPROVAL_WAITS_ON_HUMAN"), nil)},
	{tool: "dispatch_request_approval", state: "waits-on-the-human-with-no-summary",
		lookup: matrixDocument(matrixWaiting), withheld: map[string]any{"summary": "Another summary of what the human approves."},
		want: matrixIssuesWant(apitest.WantRuleAtCall("APPROVAL_WAITS_ON_HUMAN"), nil)},
	{tool: "dispatch_request_approval", state: "breaks-the-form",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsBrokenSpec)), policy: map[string]any{"summary": "Approve a spec that breaks the form."},
		want: matrixIssuesWant(apitest.WantDenied("SPEC_FORM"), nil)},
	{tool: "dispatch_request_approval", state: "defines-a-hidden-term-again",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsHiddenDefinition)), policy: map[string]any{"summary": "Approve this definition."},
		want: matrixIssuesWant(apitest.WantDenied("SPEC_FORM"), nil)},
	{tool: "dispatch_request_approval", state: "actor-of-another-session",
		lookup: matrixDocument(matrixApprovedByActor), policy: map[string]any{"summary": "A session asks for this approval.", "actor": matrixOtherSession},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession),
		restricted: new(wantTargetWritable())},
	{tool: "dispatch_request_approval", state: "private-project",
		lookup: matrixPrivateProjectDocument, policy: map[string]any{"summary": "A private document's approval."},
		want: matrixPrivateDocumentWant(apitest.WantAllowed())},

	{tool: "dispatch_plan_approve", state: "reviews-the-plan",
		lookup: matrixDocument(matrixPlan), policy: map[string]any{"version": 1}, withheld: matrixOpenIssueArgument,
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_plan_approve", state: "past-the-latest-version",
		lookup: matrixDocument(matrixPlan), policy: map[string]any{"version": 9}, withheld: matrixOpenIssueArgument,
		want: matrixIssuesWant(apitest.WantDenied("INVALID_REVIEW"), nil)},
	{tool: "dispatch_plan_approve", state: "not-the-plan",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"version": 1}, withheld: matrixOpenIssueArgument,
		want: matrixIssuesWant(apitest.WantDenied("NOT_PLAN_DOCUMENT"), nil)},
	{tool: "dispatch_plan_approve", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixPlan), policy: map[string]any{"version": 1},
		withheld: map[string]any{"issue": matrixDocumentIssue(matrixDocumentsClosed)},
		want:     matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_plan_approve", state: "deleted",
		lookup: matrixDocument(matrixMarked), policy: map[string]any{"version": 1}, withheld: matrixOpenIssueArgument,
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_plan_approve", state: "actor-of-another-session",
		lookup: matrixDocument(matrixPlan), policy: map[string]any{"version": 1, "actor": matrixOtherSession}, withheld: matrixOpenIssueArgument,
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession)},
	{tool: "dispatch_plan_approve", state: "private-project",
		lookup: matrixPrivateProjectDocument, policy: map[string]any{"version": 1}, withheld: map[string]any{"issue": matrixPrivateIssue},
		want: matrixPrivateDocumentWant(apitest.WantDenied("NOT_PLAN_DOCUMENT"))},

	{tool: "dispatch_artifact_restore", state: "live",
		lookup: matrixDocument(matrixEdited),
		want:   matrixIssuesWant(apitest.WantDenied("RESTORE_NOT_AVAILABLE"), nil)},
	{tool: "dispatch_artifact_restore", state: "deleted",
		lookup: matrixDocument(matrixMarked),
		want:   matrixIssuesWant(apitest.WantDenied("RESTORE_NOT_AVAILABLE"), nil)},
	{tool: "dispatch_artifact_restore", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment),
		want:   matrixIssuesWant(apitest.WantDenied("ARTIFACT_KIND_MISMATCH"), nil)},
	{tool: "dispatch_artifact_restore", state: "actor-of-another-session",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.WantDenied("RESTORE_NOT_AVAILABLE"), matrixProvingSession)},
	{tool: "dispatch_artifact_restore", state: "private-project",
		lookup: matrixPrivateProjectDocument,
		want:   matrixPrivateDocumentWant(apitest.WantDenied("RESTORE_NOT_AVAILABLE"))},

	{tool: "dispatch_artifact_delete", state: "untouched",
		lookup: matrixDocument(matrixUntouched),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.WantAllowed(), nil))},
	{tool: "dispatch_artifact_delete", state: "deleted",
		lookup: matrixDocument(matrixMarked),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.WantAllowed(), nil))},
	{tool: "dispatch_artifact_delete", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixClosedDocument),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil))},
	{tool: "dispatch_artifact_delete", state: "the-spec",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsOpen)),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.WantDenied("ARTIFACT_NOT_UNTOUCHED"), nil))},
	{tool: "dispatch_artifact_delete", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.WantDenied("ARTIFACT_NOT_UNTOUCHED"), nil))},
	{tool: "dispatch_artifact_delete", state: "a-project-document",
		lookup: matrixDocumentOf(matrixDocuments, matrixProjectDocument),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.WantDenied("ARTIFACT_PROJECT_DOCUMENT"), nil))},
	{tool: "dispatch_artifact_delete", state: "written",
		lookup: matrixDocument(matrixWritten),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.WantDenied("ARTIFACT_NOT_UNTOUCHED"), nil))},
	{tool: "dispatch_artifact_delete", state: "private-project",
		lookup: matrixPrivateProjectDocument,
		want:   matrixRemovalWant(matrixPrivateDocumentWant(apitest.WantDenied("ARTIFACT_NOT_UNTOUCHED")))},
}

var matrixPrivateIssue = matrixDocumentsPrivate + "-1"

var matrixPrivateProjectDocument = matrixDocumentOf(matrixPrivateIssue, matrixPrivateDocument)

func matrixClosedIssueDocument(name string) map[string]string {
	return matrixDocumentOf(matrixDocumentIssue(matrixDocumentsClosed), name)
}

var matrixOpenIssueArgument = map[string]any{"issue": matrixDocumentIssue(matrixDocumentsOpen)}
