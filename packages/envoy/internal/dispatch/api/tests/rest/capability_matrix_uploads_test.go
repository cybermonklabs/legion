//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	matrixUploads        = "MXUPL"
	matrixUploadsPrivate = "MXUPLP"
)

const (
	matrixUploadEmpty = iota + 1
	matrixUploadText
	matrixUploadClosed
	matrixUploadDeleted
	matrixUploadRetired
	matrixUploadDecisions
	matrixUploadBlank
	matrixUploadReplaced
	matrixUploadReplacedNamingAToken
	matrixUploadFirstNamingAToken
	matrixUploadEmptyToken
	matrixUploadRoleName
	matrixUploadLongName
	matrixUploadOverAFile
	matrixUploadActor
)

func matrixUpload(number int) string {
	return matrixUploads + "-" + strconv.Itoa(number)
}

const (
	matrixStandingDocument = "standing-notes.md"
	matrixDeletedDocument  = "deleted-notes.md"
	matrixRetiredDocument  = "retired-notes.md"
	matrixUploadedFile     = "matrix-file.txt"
)

var matrixStaleToken = "sha256:" + strings.Repeat("0", 64)

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "uploads",
	private: matrixUploadsPrivate,
	public:  matrixUploads,
	fill:    fillCapabilityMatrixUploads,
	cases:   capabilityMatrixUploadsCases,
	tests:   []func(*testing.T){TestCapabilityMatrixUploads},
})

func TestCapabilityMatrixUploads(t *testing.T) {
	fillCapabilityMatrixAlone(t, "uploads")
	t.Parallel()
	runCapabilityMatrix(t, "uploads")
}

func fillCapabilityMatrixUploads(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixUploads, matrixUploadsPrivate} {
		apitest.RequireTaken(t, "create project "+project, fill.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	for number := matrixUploadEmpty; number <= matrixUploadActor; number++ {
		issue := map[string]any{"project": matrixUploads, "title": fmt.Sprintf("The owner of upload state %d", number), "force": true}
		if created := apitest.CreatedIssue(t, "file "+matrixUpload(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixUpload(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixUpload(number))
		}
	}
	apitest.CreatedIssue(t, "file the private project's issue", fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixUploadsPrivate, "title": "An issue of a private project an upload names", "force": true,
	}))
	document := func(number int, name string) string {
		t.Helper()
		response := fill.AsPerson(t, http.MethodPost, "/api/v1/issues/"+matrixUpload(number)+"/artifacts", map[string]any{"name": name, "content": "# Standing notes\n\nThe text an upload replaces.\n"})
		apitest.RequireTaken(t, "upload "+name+" to "+matrixUpload(number), response, http.StatusCreated)
		return apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, response).Artifact.ID
	}
	for _, number := range []int{matrixUploadBlank, matrixUploadReplaced, matrixUploadReplacedNamingAToken} {
		document(number, matrixStandingDocument)
	}
	apitest.MarkDeleted(t, fill.database, document(matrixUploadDeleted, matrixDeletedDocument), 1)
	apitest.RetireTestDocument(t, fill.database, document(matrixUploadRetired, matrixRetiredDocument))
	apitest.RequireTaken(t, "upload "+matrixUploadedFile, apitest.MultipartRequest(t, fill.handler, "/api/v1/issues/"+matrixUpload(matrixUploadOverAFile)+"/artifacts",
		map[string]string{"name": matrixUploadedFile}, matrixUploadedFile, "text/plain", []byte("A text file a markdown upload names.\n"), apitest.BrokerTestPerson), http.StatusCreated)
	apitest.RequireTaken(t, "close "+matrixUpload(matrixUploadClosed), fill.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixUpload(matrixUploadClosed), map[string]any{"status": "done"}), http.StatusOK)
	apitest.AccessWrite(t, fill.database, "make "+matrixUploadsPrivate+" private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
		if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixUploadsPrivate, apitest.BrokerTestPerson, by); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixUploadsPrivate, model.ProjectPrivate, by); err != nil {
			return err
		}
		return nil
	})
	return nil
}

var matrixUploadsPrivateReaders = map[string]apitest.MatrixWant{
	"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE"),
}

var matrixProjectScoped = map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")}

var capabilityMatrixUploadsCases = []capabilityMatrixCase{
	{tool: "dispatch_artifact", state: "new-empty-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadEmpty)}, policy: map[string]any{"name": "matrix-notes.md", "content": ""},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_artifact", state: "new-document-with-text",
		targets: map[string]string{"issue": matrixUpload(matrixUploadText)}, policy: map[string]any{"name": "matrix-notes.md"},
		added: map[string]any{"content": "# Matrix notes\n\nText the check leaves out.\n"},
		want:  matrixIssuesWant(apitest.WantRuleAtCall("INVALID_MARKDOWN"), nil)},
	{tool: "dispatch_artifact", state: "closed-issue",
		targets: map[string]string{"issue": matrixUpload(matrixUploadClosed)}, policy: map[string]any{"name": "matrix-notes.md", "content": ""},
		want: matrixIssuesWant(apitest.WantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_artifact", state: "deleted-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadDeleted)}, policy: map[string]any{"name": matrixDeletedDocument, "content": ""},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_artifact", state: "retired-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadRetired)}, policy: map[string]any{"name": matrixRetiredDocument, "content": ""},
		want: matrixIssuesWant(apitest.WantDenied("DOCUMENT_RETIRED"), nil)},
	{tool: "dispatch_artifact", state: "decisions-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadDecisions)}, policy: map[string]any{"name": "decisions.md", "content": ""},
		want: matrixIssuesWant(apitest.WantDenied("DECISIONS_ARE_NODES"), nil)},
	{tool: "dispatch_artifact", state: "blank-over-a-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadBlank)}, policy: map[string]any{"name": matrixStandingDocument, "content": ""},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_INPUT"), nil)},
	{tool: "dispatch_artifact", state: "replace-a-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadReplaced)}, policy: map[string]any{"name": matrixStandingDocument},
		added: map[string]any{"content": "# Standing notes\n\nThe text the check leaves out.\n"},
		want:  matrixIssuesWant(apitest.WantRuleAtCall("ARTIFACT_INPUT"), nil)},
	{tool: "dispatch_artifact", state: "replace-naming-no-version",
		targets: map[string]string{"issue": matrixUpload(matrixUploadReplaced)},
		policy:  map[string]any{"name": matrixStandingDocument, "content": "# Standing notes\n\nA replacement.\n"},
		want:    matrixIssuesWant(apitest.WantRuleAtCallAnswering("PRECONDITION_REQUIRED", http.StatusBadRequest), nil)},
	{tool: "dispatch_artifact", state: "replace-naming-a-token",
		targets: map[string]string{"issue": matrixUpload(matrixUploadReplacedNamingAToken)},
		policy:  map[string]any{"name": matrixStandingDocument, "content": "# Standing notes\n\nA replacement.\n", "precondition": map[string]any{"document": matrixStaleToken}},
		want:    matrixIssuesWant(apitest.WantRuleAtCall("PRECONDITION_FAILED"), nil)},
	{tool: "dispatch_artifact", state: "first-upload-naming-a-token",
		targets: map[string]string{"issue": matrixUpload(matrixUploadFirstNamingAToken)},
		policy:  map[string]any{"name": "matrix-notes.md", "content": "", "precondition": map[string]any{"document": matrixStaleToken}},
		want:    matrixIssuesWant(apitest.WantDenied("PRECONDITION_FAILED"), nil)},
	{tool: "dispatch_artifact", state: "empty-precondition-token",
		targets: map[string]string{"issue": matrixUpload(matrixUploadEmptyToken)},
		policy:  map[string]any{"name": "matrix-notes.md", "content": "", "precondition": map[string]any{"document": ""}},
		want:    matrixIssuesWant(apitest.WantDenied("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_artifact", state: "role-document-name",
		targets: map[string]string{"issue": matrixUpload(matrixUploadRoleName)}, policy: map[string]any{"name": "plan.md", "content": ""},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_ROLE_NAME"), nil)},
	{tool: "dispatch_artifact", state: "key-past-its-bound",
		targets: map[string]string{"issue": matrixUpload(matrixUploadLongName)}, policy: map[string]any{"name": strings.Repeat("a", documentkit.MaxNewArtifactKeyBytesForTest), "content": ""},
		want: matrixIssuesWant(apitest.WantDenied("INVALID_ARTIFACT"), nil)},
	{tool: "dispatch_artifact", state: "markdown-over-a-file",
		targets: map[string]string{"issue": matrixUpload(matrixUploadOverAFile)}, policy: map[string]any{"name": matrixUploadedFile, "content": ""},
		want: matrixIssuesWant(apitest.WantDenied("ARTIFACT_KIND_MISMATCH"), nil)},
	{tool: "dispatch_artifact", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixUpload(matrixUploadActor)}, policy: map[string]any{"name": "matrix-notes.md", "content": "", "actor": matrixOtherSession},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixIssuesWant(apitest.WantAllowed(), matrixProvingSession),
		restricted: new(wantTargetNotReadable())},
	{tool: "dispatch_artifact", state: "private-issue",
		targets: map[string]string{"issue": matrixUploadsPrivate + "-1"}, policy: map[string]any{"name": "matrix-notes.md", "content": ""},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUploadsPrivateReaders)},
	{tool: "dispatch_artifact", state: "project-document",
		targets: map[string]string{"project": matrixUploads}, policy: map[string]any{"name": "matrix-project-notes.md", "content": ""},
		want: matrixIssuesWant(apitest.WantAllowed(), nil)},
	{tool: "dispatch_artifact", state: "missing-project",
		targets: map[string]string{"project": "MXUPLNONE"}, policy: map[string]any{"name": "matrix-project-notes.md", "content": ""},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixProjectScoped)},
	{tool: "dispatch_artifact", state: "private-project",
		targets: map[string]string{"project": matrixUploadsPrivate}, policy: map[string]any{"name": "matrix-project-notes.md", "content": ""},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUploadsPrivateReaders)},
}
