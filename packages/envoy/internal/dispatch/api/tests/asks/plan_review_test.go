//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestPlanReviewApprovesAPlanVersionAndNoPersonIsAsked(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "PLAN", "Approve the plan", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	plan := apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n\nOne.\n")

	recorded := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": 1})
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the plan review: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	if review := apitest.DecodeBody[model.ArtifactReview](t, recorded); review.Kind != "plan_review" || review.State != "approved" || review.Version != 1 {
		t.Fatalf("plan review = %#v, want an approved plan_review of version 1", review)
	}
	if reviews := apitest.ListReviews(t, handler, plan.Artifact.ID); len(reviews) != 1 || reviews[0].Kind != "plan_review" {
		t.Fatalf("reviews of the plan = %#v, want the one plan review", reviews)
	}
	if read := apitest.ReadApproval(t, handler, plan.Artifact.ID); read.Approval == nil || read.Approval.State != "approved" {
		t.Fatalf("plan approval = %#v, want approved", read.Approval)
	}

	refused := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+plan.Artifact.ID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	code, says := testserver.RefusalOf(t, refused)
	if refused.Code != http.StatusConflict || code != "PLAN_APPROVED_BY_REVIEW" || !strings.Contains(says, "POST /api/v2/artifacts/{id}/plan-reviews") {
		t.Fatalf("approval request on a plan: status=%d code=%s body=%s", refused.Code, code, refused.Body.String())
	}

	apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n\nTwo.\n")
	if read := apitest.ReadApproval(t, handler, plan.Artifact.ID); read.Approval.State != "stale" || read.Approval.LatestVersion != 2 {
		t.Fatalf("plan approval after a new version = %#v, want stale at version 2", read.Approval)
	}
	if again := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": 2}); again.Code != http.StatusCreated {
		t.Fatalf("record the plan review of version 2: status=%d body=%s", again.Code, again.Body.String())
	}
	if read := apitest.ReadApproval(t, handler, plan.Artifact.ID); read.Approval.State != "approved" {
		t.Fatalf("plan approval after the second review = %#v, want approved", read.Approval)
	}
}

// If this test fails because it is brittle, delete it.
func TestARestoredPlanVersionCarriesThePlanReviewsOwnKind(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "PLAN", "Restore the approved plan", "A spec\n")
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nThe service ships behind a flag.\n")
	if recorded := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews",
		map[string]any{"actor": apitest.SessionActor(), "version": 1}); recorded.Code != http.StatusCreated {
		t.Fatalf("record the plan review: status=%d body=%s", recorded.Code, recorded.Body.String())
	}

	testserver.AgentEdit(t, handler, plan.Artifact.ID, 2, apitest.ReplaceOp("behind a flag.", "behind a flag and a canary."))
	testserver.AgentEdit(t, handler, plan.Artifact.ID, 3, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."))
	if restored, approved := testserver.VersionMarkdown(t, handler, plan.Artifact.ID, 3), testserver.VersionMarkdown(t, handler, plan.Artifact.ID, 1); restored != approved {
		t.Fatalf("version 3 = %q, want version 1's text %q", restored, approved)
	}
	apitest.RequireReviewCarriedWith(t, handler, plan.Artifact.ID, 3, 1, apitest.RestoreSentence(1), nil)
	reviews := apitest.ListReviews(t, handler, plan.Artifact.ID)
	if len(reviews) != 2 || reviews[0].Version != 3 || reviews[0].Kind != "plan_review" {
		t.Fatalf("reviews of the plan = %#v, want the carry of version 3 recorded as a plan review", reviews)
	}

	carried := 0
	for _, event := range apitest.CarryEvents(t, handler, issue.Key) {
		if event.Type != "artifact.approved" {
			continue
		}
		payload := apitest.DecodePayload[struct {
			Version int    `json:"version"`
			Kind    string `json:"kind"`
		}](t, event)
		if payload.Version != 3 {
			continue
		}
		carried++
		if payload.Kind != "plan_review" {
			t.Fatalf("the restored artifact.approved = %s, want kind plan_review", event.Payload)
		}
	}
	if carried != 1 {
		t.Fatalf("artifact.approved events for version 3 = %d, want the one the carry appended", carried)
	}
}

func TestPlanReviewRefusesEveryDocumentThatIsNotAPlan(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "PLAN", "Not a plan", "A spec\n")
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "# Notes\n\nOne.\n")

	for _, artifactID := range []string{issue.PrimaryArtifactID, notes.Artifact.ID} {
		refused := apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+artifactID+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": 1})
		code, _ := testserver.RefusalOf(t, refused)
		if refused.Code != http.StatusConflict || code != "NOT_PLAN_DOCUMENT" {
			t.Fatalf("plan review of %s: status=%d code=%s body=%s", artifactID, refused.Code, code, refused.Body.String())
		}
		if reviews := apitest.ListReviews(t, handler, artifactID); len(reviews) != 0 {
			t.Fatalf("reviews of %s after the refusal = %#v, want none", artifactID, reviews)
		}
	}
}

func TestPlanReviewRefusesAVersionThePlanDoesNotHave(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "PLAN", "One version", "A spec\n")
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n")

	for _, version := range []int{0, 2} {
		refused := apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": version})
		code, _ := testserver.RefusalOf(t, refused)
		if refused.Code != http.StatusBadRequest || code != "INVALID_REVIEW" {
			t.Fatalf("plan review of version %d: status=%d code=%s body=%s", version, refused.Code, code, refused.Body.String())
		}
	}
}

func TestPlanReviewTakesAPlanRowThatCarriesNoRole(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "PLANR", "Role-less plan", "A spec\n")
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n")
	if _, err := database.Pool.Exec(context.Background(),
		`update artifacts set role = null where id = $1::uuid`, plan.Artifact.ID); err != nil {
		t.Fatalf("clear the plan's role: %v", err)
	}

	recorded := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": 1})
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the plan review of a role-less plan: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	refused := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+plan.Artifact.ID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	code, _ := testserver.RefusalOf(t, refused)
	if refused.Code != http.StatusConflict || code != "PLAN_APPROVED_BY_REVIEW" {
		t.Fatalf("approval request on a role-less plan: status=%d code=%s body=%s", refused.Code, code, refused.Body.String())
	}
}

func TestAProjectDocumentNamedPlanIsAPlainDocument(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "PROJPLAN", "A project with documents", "A spec\n")
	type requested struct {
		Ask *struct {
			ID string `json:"id"`
		} `json:"ask"`
	}
	for _, name := range []string{"notes.md", "plan.md"} {
		document := apitest.UploadDocument(t, handler, "/api/v1/projects/PROJPLAN", name, "# "+name+"\n\nOne.\n")
		if document.Artifact.IssueKey != nil {
			t.Fatalf("%s = %#v, want a project document under no issue", name, document.Artifact)
		}
		response := apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+document.Artifact.ID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
		if response.Code != http.StatusCreated {
			t.Fatalf("approval request on the project's %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		if opened := apitest.DecodeBody[requested](t, response); opened.Ask == nil || opened.Ask.ID == "" {
			t.Fatalf("approval request on the project's %s opened no ask: body=%s", name, response.Body.String())
		}
		if name != "plan.md" {
			continue
		}
		reviewed := apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+document.Artifact.ID+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": 1})
		code, _ := testserver.RefusalOf(t, reviewed)
		if reviewed.Code != http.StatusConflict || code != "NOT_PLAN_DOCUMENT" {
			t.Fatalf("plan review of the project's plan.md: status=%d code=%s body=%s", reviewed.Code, code, reviewed.Body.String())
		}
	}
}

func TestAnApprovalRequestOnAClosedIssuesPlanNamesTheClose(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "PLANC", "Closed with its plan", "A spec\n")
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n")
	if reviewed := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": 1}); reviewed.Code != http.StatusCreated {
		t.Fatalf("record the plan review while the issue is open: status=%d body=%s", reviewed.Code, reviewed.Body.String())
	}
	apitest.CloseIssue(t, handler, issue.Key)

	for _, refusedWrite := range []struct {
		route string
		body  map[string]any
	}{
		{route: "approval-requests", body: map[string]any{"actor": apitest.SessionActor()}},
		{route: "plan-reviews", body: map[string]any{"actor": apitest.SessionActor(), "version": 1}},
	} {
		refused := apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+plan.Artifact.ID+"/"+refusedWrite.route, refusedWrite.body)
		code, _ := testserver.RefusalOf(t, refused)
		if refused.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
			t.Fatalf("%s on the closed issue's plan: status=%d code=%s body=%s, want 409 ISSUE_CLOSED",
				refusedWrite.route, refused.Code, code, refused.Body.String())
		}
	}
}
