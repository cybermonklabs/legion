package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

type movedApprovalState struct {
	key          string
	spec         string
	verification string
	ask          string
}

func openMovedApprovalRequest(t *testing.T, handler http.Handler, project, title string) movedApprovalState {
	t.Helper()
	createAdviceProject(t, handler, project)
	spec := "# Transport\n\nThe design, as it stands.\n"
	issue := createAdviceIssue(t, handler, project, title, &spec)
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
	request := requestApprovalWithVerification(t, handler, issue.PrimaryArtifactID)
	if request.Approval.Version != 1 || request.Approval.RequestedVersion != 1 {
		t.Fatalf("approval request = %#v, want one at version 1 of the spec", request.Approval)
	}
	return movedApprovalState{
		key:          issue.Key,
		spec:         issue.PrimaryArtifactID,
		verification: verification.Artifact.ID,
		ask:          request.ID,
	}
}

func unchangedEdit(t *testing.T, handler http.Handler, artifactID, find string) (*testWriteAdvice, editArtifactResponse) {
	t.Helper()
	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": adviceSessionActor("session-editor"),
		"ops":   []map[string]string{replaceOp(find, find)},
	})
	advice := adviceFromResponse(t, edited.Code, edited.Body.String())
	return advice, decodeBody[editArtifactResponse](t, edited)
}

func TestMovedApprovalRequestNamesTheAskTheOwnerAndEveryDocument(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	state := openMovedApprovalRequest(t, handler, "MOVED", "Moved onto the agent")

	advice := editAdviceDocument(t, handler, state.verification, "A line the agent added.")
	moved := advice.MovedApprovalRequest
	if moved == nil {
		t.Fatalf("advice = %#v, want the approval request the edit moved", advice)
	}
	if moved.AskID != state.ask || moved.Issue != state.key || moved.Project != "" {
		t.Fatalf("moved_approval_request = %#v, want ask %s on issue %s and no project", moved, state.ask, state.key)
	}
	want := []displaymodel.MovedApprovalDocument{
		{ArtifactID: state.spec, Name: "spec.md", Primary: true, RequestedVersion: 1, Version: 1},
		{ArtifactID: state.verification, Name: "verification.md", Role: model.ArtifactRoleVerification, RequestedVersion: 1, Version: 2},
	}
	if !reflect.DeepEqual(moved.Documents, want) {
		t.Fatalf("moved_approval_request = %#v, want the documents %#v", moved, want)
	}
}

func TestMovedApprovalRequestReadsTheRoleTheSlugDecides(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	state := openMovedApprovalRequest(t, handler, "ROLELESS", "Written before the role column")
	if _, err := database.Pool.Exec(context.Background(),
		`update artifacts set role = null where id = $1`, state.verification); err != nil {
		t.Fatalf("clear the stored role: %v", err)
	}

	advice := editAdviceDocument(t, handler, state.verification, "A line the agent added.")
	moved := advice.MovedApprovalRequest
	if moved == nil || len(moved.Documents) != 2 {
		t.Fatalf("advice = %#v, want the moved request and the two documents it names", advice)
	}
	verification := moved.Documents[1]
	if verification.ArtifactID != state.verification || verification.Role != model.ArtifactRoleVerification ||
		verification.Primary || verification.RequestedVersion != 1 || verification.Version != 2 {
		t.Fatalf("moved_approval_request = %#v, want %s in the verification role at version 2, requested at 1",
			moved, state.verification)
	}
}

func TestMovedApprovalRequestComesFromTheReplaceRoute(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	state := openMovedApprovalRequest(t, handler, "UPMOVED", "Moved by an upload")

	replaced := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+state.key+"/artifacts", map[string]any{
		"actor": adviceSessionActor("session-editor"),
		"name":  "verification.md", "content": "# Verification\n\nOne, rewritten.\n",
		"precondition": map[string]string{"document": readDocumentPrecondition(t, handler, state.verification).Token},
	})
	advice := adviceFromResponse(t, replaced.Code, replaced.Body.String())
	moved := advice.MovedApprovalRequest
	if moved == nil {
		t.Fatalf("upload advice = %#v, want the approval request the upload moved", advice)
	}
	if moved.AskID != state.ask || moved.Issue != state.key || moved.Project != "" {
		t.Fatalf("moved_approval_request = %#v, want ask %s on issue %s and no project", moved, state.ask, state.key)
	}
	want := []displaymodel.MovedApprovalDocument{
		{ArtifactID: state.spec, Name: "spec.md", Primary: true, RequestedVersion: 1, Version: 1},
		{ArtifactID: state.verification, Name: "verification.md", Role: model.ArtifactRoleVerification, RequestedVersion: 1, Version: 2},
	}
	if !reflect.DeepEqual(moved.Documents, want) {
		t.Fatalf("moved_approval_request = %#v, want the documents %#v", moved, want)
	}
}

func TestMovedApprovalRequestRidesTheUploadAdviceWhenIssueAdviceFails(t *testing.T) {
	t.Parallel()
	handler, _ := newFailingAdviceHandler(t, "session_writes_since_human", 0)
	state := openMovedApprovalRequest(t, handler, "UPFAILED", "Moved by an upload whose issue advice failed")

	replaced := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+state.key+"/artifacts", map[string]any{
		"actor": adviceSessionActor("session-editor"),
		"name":  "verification.md", "content": "# Verification\n\nOne, rewritten.\n",
		"precondition": map[string]string{"document": readDocumentPrecondition(t, handler, state.verification).Token},
	})
	var envelope struct {
		Advice map[string]json.RawMessage `json:"advice"`
	}
	if err := json.Unmarshal(replaced.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode upload %q: %v", replaced.Body.String(), err)
	}
	if _, carried := envelope.Advice["issue_status"]; carried {
		t.Fatalf("upload advice = %v, want no issue state beside the document report: its read failed", envelope.Advice)
	}
	advice := adviceFromResponse(t, replaced.Code, replaced.Body.String())
	if advice.DecisionBlocks == nil || *advice.DecisionBlocks != 0 {
		t.Fatalf("upload advice = %#v, want the document's own block count: %s", advice, replaced.Body.String())
	}
	moved := advice.MovedApprovalRequest
	if moved == nil {
		t.Fatalf("upload advice = %#v, want the approval request the upload moved", advice)
	}
	if moved.AskID != state.ask || moved.Issue != state.key || moved.Project != "" {
		t.Fatalf("moved_approval_request = %#v, want ask %s on issue %s and no project", moved, state.ask, state.key)
	}
	want := []displaymodel.MovedApprovalDocument{
		{ArtifactID: state.spec, Name: "spec.md", Primary: true, RequestedVersion: 1, Version: 1},
		{ArtifactID: state.verification, Name: "verification.md", Role: model.ArtifactRoleVerification, RequestedVersion: 1, Version: 2},
	}
	if !reflect.DeepEqual(moved.Documents, want) {
		t.Fatalf("moved_approval_request = %#v, want the documents %#v", moved, want)
	}
	if len(envelope.Advice) != 2 {
		t.Fatalf("upload advice fields = %v, want the block count and the moved request alone", envelope.Advice)
	}
}

func TestMovedApprovalRequestRidesTheProjectDocumentAdvice(t *testing.T) {
	t.Parallel()
	limit := &adviceLimitProbe{read: "from artifacts" + docs.ArtifactDeletionJoin}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{issuesTestOptions: issuesTestOptions{adviceBound: testwait.UntilGiveUp(t)}, tracer: limit})
	createAdviceProject(t, handler, "PROJMOVED")
	document := uploadDocument(t, handler, "/api/v1/projects/PROJMOVED", "notes.md", "# Notes\n\nOne.\n")
	request := requestApproval(t, handler, document.Artifact.ID)

	edit := func(line string) *httptest.ResponseRecorder {
		t.Helper()
		edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/edits", map[string]any{
			"actor": adviceSessionActor("session-editor"),
			"ops":   []map[string]any{{"op": "insert", "markdown": line, "after": "end"}},
		})
		if edited.Code != http.StatusOK {
			t.Fatalf("project document edit: status=%d body=%s", edited.Code, edited.Body.String())
		}
		return edited
	}
	edited := edit("A line the agent added.")
	var envelope struct {
		Advice map[string]json.RawMessage `json:"advice"`
	}
	if err := json.Unmarshal(edited.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode project document edit %q: %v", edited.Body.String(), err)
	}
	if _, carried := envelope.Advice["issue_status"]; carried {
		t.Fatalf("project document edit advice = %v, want no issue state beside the document report", envelope.Advice)
	}
	raw, reported := envelope.Advice["moved_approval_request"]
	if !reported {
		t.Fatalf("project document edit advice = %v, want the approval request the edit moved", envelope.Advice)
	}
	var moved displaymodel.MovedApprovalRequest
	if err := json.Unmarshal(raw, &moved); err != nil {
		t.Fatalf("decode moved_approval_request %s: %v", raw, err)
	}
	if moved.AskID != request.ID || moved.Project != "PROJMOVED" || moved.Issue != "" {
		t.Fatalf("moved_approval_request = %#v, want ask %s on project PROJMOVED and no issue", moved, request.ID)
	}
	want := []displaymodel.MovedApprovalDocument{
		{ArtifactID: document.Artifact.ID, Name: "notes.md", RequestedVersion: 1, Version: 2},
	}
	if !reflect.DeepEqual(moved.Documents, want) {
		t.Fatalf("moved_approval_request = %#v, want the documents %#v", moved, want)
	}

	served.deps.AdviceBound = 0
	edit("A line under the server's own limit.")
	limit.requireLimitedRead(t)
}

func TestMovedApprovalRequestIsAbsentWhenNoRequestNamesTheDocument(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createAdviceProject(t, handler, "UNASKED")
	spec := "# Draft\n\nNobody has been asked to approve this.\n"
	issue := createAdviceIssue(t, handler, "UNASKED", "No request at all", &spec)

	advice := editAdviceDocument(t, handler, issue.PrimaryArtifactID, "A line the agent added.")
	if advice.MovedApprovalRequest != nil {
		t.Fatalf("moved_approval_request = %#v, want none: no request names the document", advice.MovedApprovalRequest)
	}
}

func TestMovedApprovalRequestIsAbsentWhenTheWritesOwnCarryAnsweredIt(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Carried, not moved", "Context\n")
	approveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)
	reviseDocument(t, handler, issue.PrimaryArtifactID, "Context", "Context, revised", 2)
	request := requestApproval(t, handler, issue.PrimaryArtifactID)

	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": adviceSessionActor("session-editor"),
		"ops":   []map[string]string{{"op": "replace", "find": "Context, revised", "with": "Context"}},
	})
	advice := adviceFromResponse(t, edited.Code, edited.Body.String())
	requireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 3, 1, restoreSentence(1), &request.ID)
	if answered := readBlockAsk(t, handler, request.ID); answered.State != "answered" {
		t.Fatalf("request after the carry = %q, want answered", answered.State)
	}
	if advice.MovedApprovalRequest != nil {
		t.Fatalf("moved_approval_request = %#v, want none: the write's own carry answered the request",
			advice.MovedApprovalRequest)
	}
}

func TestMovedApprovalRequestIsAbsentWhenTheEditStoredNoVersion(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	state := openMovedApprovalRequest(t, handler, "NOVERSION", "Moved, then an edit that changes nothing")
	advice, result := unchangedEdit(t, handler, state.verification, "One.")
	if result.Changed || result.Version != nil {
		t.Fatalf("unchanged edit before any move = %#v, want changed=false and no version", result)
	}
	if advice.MovedApprovalRequest != nil {
		t.Fatalf("moved_approval_request before any move = %#v, want none: the request still waits on the person",
			advice.MovedApprovalRequest)
	}
	if moved := editAdviceDocument(t, handler, state.verification, "A line the agent added.").MovedApprovalRequest; moved == nil {
		t.Fatal("the first edit reported no moved request, so the state this row needs was never reached")
	}

	advice, result = unchangedEdit(t, handler, state.verification, "One.")
	if result.Changed || result.Version != nil {
		t.Fatalf("unchanged edit = %#v, want changed=false and no version", result)
	}
	if advice.MovedApprovalRequest != nil {
		t.Fatalf("moved_approval_request = %#v, want none: the edit stored no version", advice.MovedApprovalRequest)
	}
}

func TestMovedApprovalRequestComesAgainOnTheNextVersion(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	state := openMovedApprovalRequest(t, handler, "AGAIN", "Moved twice")
	if moved := editAdviceDocument(t, handler, state.verification, "A line the agent added.").MovedApprovalRequest; moved == nil {
		t.Fatal("the first edit reported no moved request, so the state this row needs was never reached")
	}
	if _, result := unchangedEdit(t, handler, state.verification, "One."); result.Changed {
		t.Fatalf("unchanged edit = %#v, want changed=false", result)
	}

	advice := editAdviceDocument(t, handler, state.verification, "Another line the agent added.")
	moved := advice.MovedApprovalRequest
	if moved == nil || moved.AskID != state.ask || len(moved.Documents) != 2 {
		t.Fatalf("second move's advice = %#v, want ask %s and the two documents it names", advice, state.ask)
	}
	verification := moved.Documents[1]
	if verification.ArtifactID != state.verification || verification.RequestedVersion != 1 || verification.Version != 3 {
		t.Fatalf("moved_approval_request = %#v, want %s at version 3, requested at 1", moved, state.verification)
	}
}

func TestMovedApprovalRequestReachesAPersonsWrite(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	state := openMovedApprovalRequest(t, handler, "BYPERSON", "Moved by a person")

	edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+state.verification+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "markdown": "A line alice added.", "after": "end"}},
	}, "alice")
	advice := adviceFromResponse(t, edited.Code, edited.Body.String())
	moved := advice.MovedApprovalRequest
	if moved == nil || moved.AskID != state.ask || len(moved.Documents) != 2 {
		t.Fatalf("a person's edit advice = %#v, want ask %s and the two documents it names", advice, state.ask)
	}
	verification := moved.Documents[1]
	if verification.ArtifactID != state.verification || verification.RequestedVersion != 1 || verification.Version != 2 {
		t.Fatalf("moved_approval_request = %#v, want %s at version 2, requested at 1", moved, state.verification)
	}
}

func TestMovedApprovalRequestNamesTheDocumentACarryLeftBehind(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Carried one half", "Context\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
	reviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	reviseDocument(t, handler, issue.PrimaryArtifactID, "Context", "Context, revised", 2)
	request := requestApprovalWithVerification(t, handler, issue.PrimaryArtifactID)

	reviseDocument(t, handler, issue.PrimaryArtifactID, "Context, revised", "Context", 3)
	requireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 3, 1, restoreSentence(1), &request.ID)
	if still := readBlockAsk(t, handler, request.ID); still.State != "open" {
		t.Fatalf("request after the carry = %q, want it still open for the Verification document", still.State)
	}

	advice := editAdviceDocument(t, handler, verification.Artifact.ID, "A line the agent added.")
	moved := advice.MovedApprovalRequest
	if moved == nil || moved.AskID != request.ID || moved.Issue != issue.Key {
		t.Fatalf("advice = %#v, want ask %s on issue %s", advice, request.ID, issue.Key)
	}
	want := []displaymodel.MovedApprovalDocument{
		{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Primary: true, RequestedVersion: 2, Version: 3},
		{ArtifactID: verification.Artifact.ID, Name: "verification.md", Role: model.ArtifactRoleVerification, RequestedVersion: 1, Version: 2},
	}
	if !reflect.DeepEqual(moved.Documents, want) {
		t.Fatalf("moved_approval_request = %#v, want the documents %#v", moved, want)
	}
}

func TestMovedApprovalRequestNamesThePrimaryDocumentAndTheVerificationRole(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	state := openMovedApprovalRequest(t, handler, "INCLUDEVER", "The pair the flag is read from")

	advice := editAdviceDocument(t, handler, state.spec, "A line the agent added.")
	moved := advice.MovedApprovalRequest
	if moved == nil || len(moved.Documents) != 2 {
		t.Fatalf("advice = %#v, want the moved request over the spec and the Verification document", advice)
	}
	first := moved.Documents[0]
	if first.ArtifactID != state.spec || !first.Primary || first.Role != "" ||
		first.RequestedVersion != 1 || first.Version != 2 {
		t.Fatalf("moved_approval_request = %#v, want %s first, the issue's primary document in no role at version 2, requested at 1",
			moved, state.spec)
	}
	second := moved.Documents[1]
	if second.ArtifactID != state.verification || second.Primary || second.Role != model.ArtifactRoleVerification ||
		second.RequestedVersion != 1 || second.Version != 1 {
		t.Fatalf("moved_approval_request = %#v, want %s second, in the verification role and still at version 1",
			moved, state.verification)
	}
}
