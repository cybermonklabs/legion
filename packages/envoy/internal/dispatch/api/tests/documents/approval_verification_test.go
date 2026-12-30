//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestApprovalRequestWithTheVerificationDocumentReviewsBoth(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "VER", "Approve both", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	verification := apitest.UploadDocument(t, handler, owner, "verification.md", "# Verification\n\nOne.\n")

	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "summary": "A live sync replaces the export.", "include_verification": true})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval of both: status=%d body=%s", requested.Code, requested.Body.String())
	}
	request := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, requested)
	if request.Ask == nil || len(request.Ask.Approval.Documents) != 2 {
		t.Fatalf("approval ask = %#v, want one ask naming two documents", request.Ask)
	}
	want := "Approve spec.md (version 1) and verification.md (version 1)? A live sync replaces the export."
	if request.Ask.Question != want {
		t.Fatalf("question = %q, want %q", request.Ask.Question, want)
	}
	if request.Ask.Approval.Documents[0].ArtifactID != issue.PrimaryArtifactID ||
		request.Ask.Approval.Documents[1].ArtifactID != verification.Artifact.ID {
		t.Fatalf("documents = %#v, want the spec then the Verification document", request.Ask.Approval.Documents)
	}
	for _, artifactID := range []string{issue.PrimaryArtifactID, verification.Artifact.ID} {
		read := apitest.ReadApproval(t, handler, artifactID)
		if read.Approval == nil || read.Approval.State != "awaiting" || read.Approval.AskID == nil || *read.Approval.AskID != request.Ask.ID {
			t.Fatalf("approval of %s = %#v, want awaiting on the one request", artifactID, read.Approval)
		}
	}

	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+request.Ask.ID+"/answer",
		map[string]any{"selected": []string{"Approve"}}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("approve both: status=%d body=%s", answered.Code, answered.Body.String())
	}
	for _, artifactID := range []string{issue.PrimaryArtifactID, verification.Artifact.ID} {
		reviews := apitest.ListReviews(t, handler, artifactID)
		if len(reviews) != 1 || reviews[0].State != "approved" || reviews[0].Version != 1 || reviews[0].Kind != "person" {
			t.Fatalf("reviews of %s = %#v, want one person's approval of version 1", artifactID, reviews)
		}
		if read := apitest.ReadApproval(t, handler, artifactID); read.Approval.State != "approved" {
			t.Fatalf("approval of %s after the answer = %#v, want approved", artifactID, read.Approval)
		}
	}
	approvals := 0
	for _, event := range apitest.IssueEvents(t, handler, issue.Key) {
		if event.Type == "artifact.approved" {
			approvals++
		}
	}
	if approvals != 2 {
		t.Fatalf("artifact.approved events = %d, want one per document", approvals)
	}
}

func TestApprovalRequestWithoutTheFlagLeavesTheVerificationDocumentAlone(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "VER", "Approve the spec", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")

	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	request := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, requested)
	if request.Ask == nil || len(request.Ask.Approval.Documents) != 1 || request.Ask.Question != "Approve spec.md (version 1)?" {
		t.Fatalf("approval ask = %#v, want the spec alone", request.Ask)
	}
	if read := apitest.ReadApproval(t, handler, verification.Artifact.ID); read.Approval == nil || read.Approval.State != "draft" {
		t.Fatalf("Verification document while the spec's request is open = %#v, want draft", read.Approval)
	}

	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+request.Ask.ID+"/answer",
		map[string]any{"selected": []string{"Approve"}}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("approve the spec: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if reviews := apitest.ListReviews(t, handler, verification.Artifact.ID); len(reviews) != 0 {
		t.Fatalf("reviews of the Verification document = %#v, want none", reviews)
	}
}

func TestApprovalRequestWithTheVerificationDocumentRefusesAnIssueThatHasNone(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "VER", "No verification", "A spec\n")

	refused := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "include_verification": true})
	code, _ := testserver.RefusalOf(t, refused)
	if refused.Code != http.StatusConflict || code != "NO_VERIFICATION_DOCUMENT" {
		t.Fatalf("request with no Verification document: status=%d code=%s body=%s", refused.Code, code, refused.Body.String())
	}
	if read := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID); read.Approval.State != "draft" {
		t.Fatalf("spec after the refusal = %#v, want draft with nothing opened", read.Approval)
	}
}

func TestApprovalRequestWithTheVerificationDocumentRefusesEveryDocumentButTheSpec(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "VER", "Only the spec", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	verification := apitest.UploadDocument(t, handler, owner, "verification.md", "# Verification\n\nOne.\n")
	notes := apitest.UploadDocument(t, handler, owner, "notes.md", "# Notes\n\nOne.\n")

	for _, artifactID := range []string{verification.Artifact.ID, notes.Artifact.ID} {
		refused := apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+artifactID+"/approval-requests",
			map[string]any{"actor": apitest.SessionActor(), "include_verification": true})
		code, _ := testserver.RefusalOf(t, refused)
		if refused.Code != http.StatusConflict || code != "NOT_SPEC_DOCUMENT" {
			t.Fatalf("request with include_verification on %s: status=%d code=%s body=%s",
				artifactID, refused.Code, code, refused.Body.String())
		}
		if read := apitest.ReadApproval(t, handler, artifactID); read.Approval.State != "draft" {
			t.Fatalf("%s after the refusal = %#v, want draft with nothing opened", artifactID, read.Approval)
		}
	}

	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+verification.Artifact.ID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval of the Verification document alone: status=%d body=%s", requested.Code, requested.Body.String())
	}
	request := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, requested)
	if request.Ask == nil || len(request.Ask.Approval.Documents) != 1 ||
		request.Ask.Approval.Documents[0].ArtifactID != verification.Artifact.ID {
		t.Fatalf("approval ask = %#v, want the Verification document alone", request.Ask)
	}
}

func TestANewVerificationVersionMovesTheRequestThatNamesBoth(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "VER", "Move both", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	verification := apitest.UploadDocument(t, handler, owner, "verification.md", "# Verification\n\nOne.\n")

	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "include_verification": true})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval of both: status=%d body=%s", requested.Code, requested.Body.String())
	}
	askID := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, requested).Ask.ID

	apitest.UploadDocument(t, handler, owner, "verification.md", "# Verification\n\nTwo.\n")
	moved := apitest.ReadAskDetail(t, handler, askID)
	want := "Approve spec.md (version 1) and verification.md (version 2)?"
	if moved.Question != want || moved.WaitingOn != "agent" {
		t.Fatalf("ask after a new Verification version = %q waiting on %q, want %q waiting on the agent", moved.Question, moved.WaitingOn, want)
	}
	if read := apitest.ReadApproval(t, handler, verification.Artifact.ID); read.Approval.State != "awaiting" || read.Approval.WaitingOn != "agent" {
		t.Fatalf("Verification document after its new version = %#v, want awaiting on the agent", read.Approval)
	}
}
