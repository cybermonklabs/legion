//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func contentReviews(t *testing.T, handler http.Handler, id string) []model.ArtifactReview {
	t.Helper()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+id+"/reviews", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("reviews: %d %s", read.Code, read.Body)
	}
	return apitest.DecodeBody[[]model.ArtifactReview](t, read)
}

func TestEveryApprovalReadNamesTheApprovedBytes(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "HASH", "Approve bytes", "Approve me ☕\n")
	id := issue.PrimaryArtifactID
	h1 := apitest.ContentHash(testserver.VersionMarkdown(t, handler, id, 1))
	apitest.ReviewDocument(t, handler, id, "alice", "approved", "")
	reviews := contentReviews(t, handler, id)
	if len(reviews) != 1 || reviews[0].ContentSHA256 == nil || *reviews[0].ContentSHA256 != h1 || reviews[0].ContentSHA256Source == nil || *reviews[0].ContentSHA256Source != "insert" {
		t.Fatalf("reviews = %#v", reviews)
	}
	checkRead := func(state string, version int, hash string) {
		t.Helper()
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+id, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read: %d %s", read.Code, read.Body)
		}
		artifact := apitest.DecodeBody[model.Artifact](t, read)
		approval := artifact.Approval
		if approval == nil || approval.State != state || approval.ContentSHA256 == nil || *approval.ContentSHA256 != h1 || approval.ContentSHA256Source == nil || *approval.ContentSHA256Source != "insert" {
			t.Fatalf("approval = %#v", approval)
		}
		read = apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+id+"/versions/"+strconv.Itoa(version), nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("version: %d %s", read.Code, read.Body)
		}
		got := apitest.DecodeBody[model.Version](t, read)
		if got.SHA256 == nil || *got.SHA256 != hash {
			t.Fatalf("version sha256 = %v, want %s", got.SHA256, hash)
		}
	}
	checkRead("approved", 1, h1)
	found := false
	for _, event := range apitest.IssueEvents(t, handler, issue.Key) {
		if event.Type != "artifact.approved" {
			continue
		}
		var payload model.ArtifactReviewEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ContentSHA256 == nil || *payload.ContentSHA256 != h1 || payload.ContentSHA256Source == nil || *payload.ContentSHA256Source != "insert" {
			t.Fatalf("event = %#v", payload)
		}
		found = true
	}
	if !found {
		t.Fatal("no artifact.approved event")
	}
	apitest.ReviseDocument(t, handler, id, "Approve me ☕", "Changed.", 2)
	h2 := apitest.ContentHash(testserver.VersionMarkdown(t, handler, id, 2))
	if h1 == h2 {
		t.Fatal("fixture hashes do not differ")
	}
	checkRead("stale", 2, h2)
	requested := apitest.ReviewDocument(t, handler, id, "alice", "changes_requested", "Please revise.")
	if requested.ContentSHA256 == nil || *requested.ContentSHA256 != h2 {
		t.Fatalf("changes request = %#v", requested)
	}
	for _, event := range apitest.IssueEvents(t, handler, issue.Key) {
		if event.Type != "artifact.changes_requested" {
			continue
		}
		var payload model.ArtifactReviewEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ContentSHA256 == nil || *payload.ContentSHA256 != h2 || payload.ContentSHA256Source == nil || *payload.ContentSHA256Source != "insert" {
			t.Fatalf("changes event = %#v", payload)
		}
		return
	}
	t.Fatal("no artifact.changes_requested event")
}

// If this test fails because it is brittle, delete it.
func TestACarriedApprovalPinsTheVersionItCarriesTo(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	apitest.RegisterTwoBuilds(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "CARR", "Carry bytes", "Context\n\n"+apitest.WaveAsk)
	id := issue.PrimaryArtifactID
	asks := apitest.IndexedDecisionBlocks(t, handler, issue.Key, id, map[string]string{"wave": "How many regions take the first wave?"})
	testserver.AwaitVersionText(t, handler, id, "the block written in step with its open ask",
		apitest.Contains(`:::ask{#wave urgency="med" multiple="false" state="open"}`))
	testserver.AwaitSettled(t, database, id)
	approved := apitest.LatestVersion(t, database, id).Number
	apitest.ApproveVersion(t, handler, id, "alice", approved)
	h1 := apitest.ContentHash(testserver.VersionMarkdown(t, handler, id, approved))
	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "Two regions first.", nil)
	apitest.WaitForArtifactVersion(t, handler, id, approved+1)
	apitest.RequireReviewCarriedWith(t, handler, id, approved+1, approved, apitest.AttributeRemovalSentence(approved), nil)
	h2 := apitest.ContentHash(testserver.VersionMarkdown(t, handler, id, approved+1))
	reviews := contentReviews(t, handler, id)
	if h2 == h1 || len(reviews) != 2 || reviews[0].ContentSHA256 == nil || *reviews[0].ContentSHA256 != h2 || reviews[0].ContentSHA256Source == nil || *reviews[0].ContentSHA256Source != "insert" {
		t.Fatalf("carried reviews = %#v; hashes %s / %s", reviews, h1, h2)
	}
}
