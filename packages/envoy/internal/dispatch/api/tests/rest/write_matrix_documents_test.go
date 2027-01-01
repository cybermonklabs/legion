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

var _ = registerWriteMatrixFamily(writeMatrixFamily{
	name:    "documents",
	private: matrixDocumentsPrivate,
	public:  matrixDocuments,
	options: func(*testing.T) testserver.TestServerOptions {
		return testserver.TestServerOptions{SpecRoots: matrixDocumentIssue(matrixDocumentsSpecRoot) + "," + matrixDocumentsPrivate + "-1"}
	},
	fill:  fillWriteMatrixDocuments,
	cases: writeMatrixDocumentsCases,
	tests: []func(*testing.T){TestWriteMatrixDocuments1, TestWriteMatrixDocuments2, TestWriteMatrixDocuments3, TestWriteMatrixDocuments4},
})

func TestWriteMatrixDocuments1(t *testing.T) {
	fillWriteMatrixAlone(t, "documents")
	t.Parallel()
	runWriteMatrix(t, "documents")
}

func TestWriteMatrixDocuments2(t *testing.T) {
	fillWriteMatrixAlone(t, "documents")
	t.Parallel()
	runWriteMatrix(t, "documents")
}

func TestWriteMatrixDocuments3(t *testing.T) {
	fillWriteMatrixAlone(t, "documents")
	t.Parallel()
	runWriteMatrix(t, "documents")
}

func TestWriteMatrixDocuments4(t *testing.T) {
	fillWriteMatrixAlone(t, "documents")
	t.Parallel()
	runWriteMatrix(t, "documents")
}

func TestAnApprovalRefusalWithholdsAHiddenDefinition(t *testing.T) {
	fillWriteMatrixAlone(t, "documents")
	t.Parallel()
	for _, reader := range []struct {
		class string
		sees  bool
	}{{"browser", true}, {"person-broker", false}, {"writing-personal", false}} {
		t.Run(reader.class, func(t *testing.T) {
			rig := newWriteMatrixRig(t, writeMatrixFamilies["documents"], reader.class)
			var artifactID string
			if err := rig.Database.Pool.QueryRow(t.Context(), matrixSpecOf(matrixDocumentIssue(matrixDocumentsHiddenDefinition))["artifact"]).Scan(&artifactID); err != nil {
				t.Fatal(err)
			}
			targets := map[string]string{"artifact": artifactID}
			policy := map[string]any{"summary": "Approve this definition."}
			call := rig.MakeCall(t, rig.class, "dispatch_request_approval", callArguments(targets, policy), nil)
			apitest.RequireCall(t, "the approval request", call, apitest.CallRefused("SPEC_FORM"))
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
				if strings.Contains(call.Body, hidden) != reader.sees {
					t.Errorf("the approval request's body %s names %q contrary to reader visibility %t", call.Body, hidden, reader.sees)
				}
			}
		})
	}
}

func fillWriteMatrixDocuments(t *testing.T, fill writeMatrixFill) error {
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
	for _, each := range writeMatrixDocumentsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s on %s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

var matrixPersonScopeRequired = map[string]apitest.CallWant{
	"project-scoped": apitest.CallRefused("OAUTH_SCOPE_REQUIRED"), "service-broker": apitest.CallRefused("OAUTH_SCOPE_REQUIRED"),
	"shared-agent": apitest.CallRefused("OAUTH_SCOPE_REQUIRED"), "service-token": apitest.CallRefused("OAUTH_SCOPE_REQUIRED"),
}

func matrixRemovalWant(want func(apitest.CredentialClass) apitest.CallWant) func(apitest.CredentialClass) apitest.CallWant {
	return func(class apitest.CredentialClass) apitest.CallWant {
		if refusal, refused := matrixPersonScopeRequired[class.Name]; refused {
			return refusal
		}
		return want(class)
	}
}

func matrixPrivateDocumentWant(reader apitest.CallWant) func(apitest.CredentialClass) apitest.CallWant {
	return matrixIssuesWant(wantTargetNotReadable(), map[string]apitest.CallWant{"browser": reader, "project-scoped": apitest.CallRefused("PROJECT_SCOPE")})
}

var matrixEditOps = []any{map[string]any{"op": "insert", "after": "end", "markdown": "A paragraph the matrix adds."}}

var writeMatrixDocumentsCases = []writeMatrixCase{
	{tool: "dispatch_doc_edit", state: "anchored-in-the-live-document",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.CallTakenOr("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_doc_edit", state: "under-a-precondition",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{"document": "sha256:the-matrix-read-another"}},
		want: matrixIssuesWant(apitest.CallTakenOr("PRECONDITION_FAILED"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-no-token",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{}},
		want: matrixIssuesWant(apitest.CallTakenOr("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-a-blank-token",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{"document": ""}},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-a-document-and-blocks",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": matrixEditOps,
			"precondition": map[string]any{"document": matrixStaleToken, "blocks": []any{map[string]any{"id": "b1", "token": matrixStaleToken}}}},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-a-block-twice",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": matrixEditOps,
			"precondition": map[string]any{"blocks": []any{map[string]any{"id": "b1", "token": matrixStaleToken}, map[string]any{"id": "b1", "token": matrixStaleToken}}}},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "table-edit-under-a-precondition-naming-a-document-and-blocks",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": []any{map[string]any{"op": "delete_row", "block": "matrix-no-such-table", "index": 99}},
			"precondition": map[string]any{"document": matrixStaleToken, "blocks": []any{map[string]any{"id": "b1", "token": matrixStaleToken}}}},
		want: matrixIssuesWant(apitest.CallTakenOr("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_doc_edit", state: "replace-naming-no-with",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.CallTakenOr("REPLACE_FIELDS"), nil)},
	{tool: "dispatch_doc_edit", state: "replace-carrying-markdown-for-with",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha", "markdown": "beta"}}},
		want:       matrixIssuesWant(apitest.CallRefused("REPLACE_FIELDS"), nil),
		restricted: matrixBodyBeforeTheTarget("REPLACE_FIELDS")},
	{tool: "dispatch_doc_edit", state: "deleted",
		lookup: matrixDocument(matrixMarked), arguments: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.CallRefused("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_doc_edit", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixClosedDocument), arguments: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.CallRefused("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_doc_edit", state: "retired",
		lookup: matrixDocument(matrixRetired), arguments: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.CallRefused("DOCUMENT_RETIRED"), nil)},
	{tool: "dispatch_doc_edit", state: "retired-decisions",
		lookup: matrixDocument(matrixRetiredDecision), arguments: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.CallRefused("DECISIONS_ARE_NODES"), nil)},
	{tool: "dispatch_doc_edit", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment), arguments: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(apitest.CallRefused("NOT_DOCUMENT"), nil)},
	{tool: "dispatch_doc_edit", state: "actor-of-another-session",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"ops": matrixEditOps},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.CallTakenOr("TARGET_NOT_FOUND"), matrixProvingSession)},
	{tool: "dispatch_doc_edit", state: "private-project",
		lookup: matrixPrivateProjectDocument, arguments: map[string]any{"ops": matrixEditOps},
		want: matrixPrivateDocumentWant(apitest.CallTakenOr("TARGET_NOT_FOUND"))},

	{tool: "dispatch_request_approval", state: "opens-a-request",
		lookup: matrixDocument(matrixApproved), arguments: map[string]any{"summary": "The matrix asks the human to approve this."},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_request_approval", state: "summary-at-the-input-bound",
		lookup: matrixDocument(matrixApprovedAtInputBound), arguments: map[string]any{"summary": strings.Repeat("x", 998) + "\U0001F600"},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_request_approval", state: "summary-past-the-input-bound",
		lookup: matrixDocument(matrixApproved), arguments: map[string]any{"summary": strings.Repeat("x", 999) + "\U0001F600"},
		want: matrixIssuesWant(apitest.CallRefused("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "raw-summary-past-the-input-bound",
		lookup: matrixDocument(matrixApproved), arguments: map[string]any{"summary": strings.Repeat("\r\n", 500) + "x"},
		want: matrixIssuesWant(apitest.CallRefused("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "blank-summary-past-the-input-bound",
		lookup: matrixDocument(matrixApproved), arguments: map[string]any{"summary": strings.Repeat(" ", 1001)},
		want: matrixIssuesWant(apitest.CallRefused("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "blank-summary",
		lookup: matrixDocument(matrixApproved), arguments: map[string]any{"summary": "   "},
		want: matrixIssuesWant(apitest.CallRefused("SUMMARY_INPUT"), nil)},
	{tool: "dispatch_request_approval", state: "summary-past-the-bound",
		lookup: matrixDocument(matrixApproved), arguments: map[string]any{"summary": strings.Repeat("a", contracts.DispatchEventBodyMax+1)},
		want: matrixIssuesWant(apitest.CallRefused("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "deleted",
		lookup: matrixDocument(matrixMarked), arguments: map[string]any{"summary": "A deleted document's approval."},
		want: matrixIssuesWant(apitest.CallRefused("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_request_approval", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixClosedDocument), arguments: map[string]any{"summary": "A closed issue's approval."},
		want: matrixIssuesWant(apitest.CallRefused("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_request_approval", state: "a-plan",
		lookup: matrixDocument(matrixPlan), arguments: map[string]any{"summary": "A plan's approval."},
		want: matrixIssuesWant(apitest.CallRefused("PLAN_APPROVED_BY_REVIEW"), nil)},
	{tool: "dispatch_request_approval", state: "verification-beside-no-spec",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"summary": "Approve it with its Verification.", "include_verification": true},
		want: matrixIssuesWant(apitest.CallRefused("NOT_SPEC_DOCUMENT"), nil)},
	{tool: "dispatch_request_approval", state: "spec-with-no-verification",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsOpen)), arguments: map[string]any{"summary": "Approve the spec with its Verification.", "include_verification": true},
		want: matrixIssuesWant(apitest.CallRefused("NO_VERIFICATION_DOCUMENT"), nil)},
	{tool: "dispatch_request_approval", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment), arguments: map[string]any{"summary": "A file's approval."},
		want: matrixIssuesWant(apitest.CallRefused("NOT_DOCUMENT"), nil)},
	{tool: "dispatch_request_approval", state: "waits-on-the-human",
		lookup: matrixDocument(matrixWaiting), arguments: map[string]any{"summary": "Another summary of what the human approves."},
		want: matrixIssuesWant(apitest.CallRefused("APPROVAL_WAITS_ON_HUMAN"), nil)},
	{tool: "dispatch_request_approval", state: "waits-on-the-human-with-no-summary",
		lookup: matrixDocument(matrixWaiting), arguments: map[string]any{"summary": "Another summary of what the human approves."},
		want: matrixIssuesWant(apitest.CallTakenOr("APPROVAL_WAITS_ON_HUMAN"), nil)},
	{tool: "dispatch_request_approval", state: "breaks-the-form",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsBrokenSpec)), arguments: map[string]any{"summary": "Approve a spec that breaks the form."},
		want: matrixIssuesWant(apitest.CallRefused("SPEC_FORM"), nil)},
	{tool: "dispatch_request_approval", state: "defines-a-hidden-term-again",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsHiddenDefinition)), arguments: map[string]any{"summary": "Approve this definition."},
		want: matrixIssuesWant(apitest.CallRefused("SPEC_FORM"), nil)},
	{tool: "dispatch_request_approval", state: "actor-of-another-session",
		lookup: matrixDocument(matrixApprovedByActor), arguments: map[string]any{"summary": "A session asks for this approval."},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixIssuesWant(apitest.CallTaken(), matrixProvingSession),
		restricted: new(apitest.CallWant{})},
	{tool: "dispatch_request_approval", state: "private-project",
		lookup: matrixPrivateProjectDocument, arguments: map[string]any{"summary": "A private document's approval."},
		want: matrixPrivateDocumentWant(apitest.CallTaken())},

	{tool: "dispatch_plan_approve", state: "reviews-the-plan",
		lookup: matrixDocument(matrixPlan), arguments: map[string]any{"version": 1, "issue": matrixDocumentIssue(matrixDocumentsOpen)},
		want: matrixIssuesWant(apitest.CallTaken(), nil)},
	{tool: "dispatch_plan_approve", state: "past-the-latest-version",
		lookup: matrixDocument(matrixPlan), arguments: map[string]any{"version": 9, "issue": matrixDocumentIssue(matrixDocumentsOpen)},
		want: matrixIssuesWant(apitest.CallRefused("INVALID_REVIEW"), nil)},
	{tool: "dispatch_plan_approve", state: "not-the-plan",
		lookup: matrixDocument(matrixEdited), arguments: map[string]any{"version": 1, "issue": matrixDocumentIssue(matrixDocumentsOpen)},
		want: matrixIssuesWant(apitest.CallRefused("NOT_PLAN_DOCUMENT"), nil)},
	{tool: "dispatch_plan_approve", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixPlan), arguments: map[string]any{"version": 1, "issue": matrixDocumentIssue(matrixDocumentsClosed)},
		want: matrixIssuesWant(apitest.CallRefused("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_plan_approve", state: "deleted",
		lookup: matrixDocument(matrixMarked), arguments: map[string]any{"version": 1, "issue": matrixDocumentIssue(matrixDocumentsOpen)},
		want: matrixIssuesWant(apitest.CallRefused("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_plan_approve", state: "actor-of-another-session",
		lookup: matrixDocument(matrixPlan), arguments: map[string]any{"version": 1, "issue": matrixDocumentIssue(matrixDocumentsOpen)},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(apitest.CallTaken(), matrixProvingSession)},
	{tool: "dispatch_plan_approve", state: "private-project",
		lookup: matrixPrivateProjectDocument, arguments: map[string]any{"version": 1, "issue": matrixPrivateIssue},
		want: matrixPrivateDocumentWant(apitest.CallRefused("NOT_PLAN_DOCUMENT"))},

	{tool: "dispatch_artifact_restore", state: "live",
		lookup: matrixDocument(matrixEdited),
		want:   matrixIssuesWant(apitest.CallRefused("RESTORE_NOT_AVAILABLE"), nil)},
	{tool: "dispatch_artifact_restore", state: "deleted",
		lookup: matrixDocument(matrixMarked),
		want:   matrixIssuesWant(apitest.CallRefused("RESTORE_NOT_AVAILABLE"), nil)},
	{tool: "dispatch_artifact_restore", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment),
		want:   matrixIssuesWant(apitest.CallRefused("ARTIFACT_KIND_MISMATCH"), nil)},
	{tool: "dispatch_artifact_restore", state: "actor-of-another-session",
		lookup: matrixDocument(matrixEdited),
		added:  map[string]any{"actor": matrixOtherSession},
		want:   matrixIssuesWant(apitest.CallRefused("RESTORE_NOT_AVAILABLE"), matrixProvingSession)},
	{tool: "dispatch_artifact_restore", state: "private-project",
		lookup: matrixPrivateProjectDocument,
		want:   matrixPrivateDocumentWant(apitest.CallRefused("RESTORE_NOT_AVAILABLE"))},

	{tool: "dispatch_artifact_delete", state: "untouched",
		lookup: matrixDocument(matrixUntouched),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.CallTaken(), nil))},
	{tool: "dispatch_artifact_delete", state: "deleted",
		lookup: matrixDocument(matrixMarked),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.CallTaken(), nil))},
	{tool: "dispatch_artifact_delete", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixClosedDocument),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.CallRefused("ISSUE_CLOSED"), nil))},
	{tool: "dispatch_artifact_delete", state: "the-spec",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsOpen)),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.CallRefused("ARTIFACT_NOT_UNTOUCHED"), nil))},
	{tool: "dispatch_artifact_delete", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.CallRefused("ARTIFACT_NOT_UNTOUCHED"), nil))},
	{tool: "dispatch_artifact_delete", state: "a-project-document",
		lookup: matrixDocumentOf(matrixDocuments, matrixProjectDocument),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.CallRefused("ARTIFACT_PROJECT_DOCUMENT"), nil))},
	{tool: "dispatch_artifact_delete", state: "written",
		lookup: matrixDocument(matrixWritten),
		want:   matrixRemovalWant(matrixIssuesWant(apitest.CallRefused("ARTIFACT_NOT_UNTOUCHED"), nil))},
	{tool: "dispatch_artifact_delete", state: "private-project",
		lookup: matrixPrivateProjectDocument,
		want:   matrixRemovalWant(matrixPrivateDocumentWant(apitest.CallRefused("ARTIFACT_NOT_UNTOUCHED")))},
}

var matrixPrivateIssue = matrixDocumentsPrivate + "-1"

var matrixPrivateProjectDocument = matrixDocumentOf(matrixPrivateIssue, matrixPrivateDocument)

func matrixClosedIssueDocument(name string) map[string]string {
	return matrixDocumentOf(matrixDocumentIssue(matrixDocumentsClosed), name)
}
