//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestParentApprovalDoesNotSatisfyAPersonsApprovalRequest(t *testing.T) {
	for _, tc := range []struct {
		name                string
		verificationOnly    bool
		combined            bool
		personApprovedSpec  bool
		personApprovedCheck bool
		wantAsk             bool
	}{
		{name: "spec alone", wantAsk: true},
		{name: "Verification alone", verificationOnly: true, wantAsk: true},
		{name: "both parent-approved", combined: true, wantAsk: true},
		{name: "only Verification person-approved", combined: true, personApprovedCheck: true, wantAsk: true},
		{name: "only spec person-approved", combined: true, personApprovedSpec: true, wantAsk: true},
		{name: "both person-approved", combined: true, personApprovedSpec: true, personApprovedCheck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewParentApprovalFixture(t)
			handler := f.Rig.Handler
			child, verification := f.ChildWithParentApprovals(t)

			specDoc := model.AskApprovalDocument{ArtifactID: child.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1}
			checkDoc := model.AskApprovalDocument{ArtifactID: verification.Artifact.ID, Name: "verification.md", Version: 2, RequestedVersion: 2}
			if tc.personApprovedSpec {
				apitest.ReviewDocument(t, handler, specDoc.ArtifactID, "alice", "approved", "")
			}
			if tc.personApprovedCheck {
				apitest.ReviewDocument(t, handler, checkDoc.ArtifactID, "alice", "approved", "")
			}
			documents := []model.AskApprovalDocument{specDoc}
			switch {
			case tc.verificationOnly:
				documents[0] = checkDoc
			case tc.combined:
				documents = append(documents, checkDoc)
			}
			path := "/api/v1/artifacts/" + documents[0].ArtifactID + "/approval-requests"
			input := map[string]any{"actor": apitest.SessionActor(), "include_verification": tc.combined}
			response := apitest.SessionRequest(t, handler, http.MethodPost, path, input)
			if tc.wantAsk {
				apitest.RequireTaken(t, "request a person's approval despite the parent's review", response, http.StatusCreated)
				ask := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, response).Ask
				if ask == nil || ask.ID == "" {
					t.Fatalf("approval request opened no ask: %s", response.Body)
				}
				open := requireOpenChildApprovalRequest(t, handler, ask.ID, child.Key, documents...)
				if open.WaitingOn != "human" || open.WaitingOnPerson != "alice" {
					t.Fatalf("approval request waits on %q (%q), want Alice", open.WaitingOn, open.WaitingOnPerson)
				}
				answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
					map[string]any{"selected": []string{"Approve"}, "expected_edited_at": open.EditedAt}, "alice")
				apitest.RequireTaken(t, "Alice approves the requested versions", answered, http.StatusOK)
				requireAliceAnsweredChildApproval(t, testserver.ReadBlockAsk(t, handler, ask.ID))
				response = apitest.SessionRequest(t, handler, http.MethodPost, path, input)
			} else {
				f.RequireNoAsk(t, child.Key)
			}
			apitest.RequireTaken(t, "the standing person approvals need no request", response, http.StatusOK)
			settled := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, response)
			if settled.Ask != nil || settled.Version != documents[0].Version {
				t.Fatalf("request after person approval = %+v, want no ask at version %d", settled, documents[0].Version)
			}
		})
	}
}

func TestDocumentShowsOpenPersonRequestAlongsideParentApproval(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	handler := f.Rig.Handler
	child, verification := f.ChildWithParentApprovals(t)
	documents := []model.AskApprovalDocument{
		{ArtifactID: child.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1},
		{ArtifactID: verification.Artifact.ID, Name: "verification.md", Version: 2, RequestedVersion: 2},
	}

	currentApproval := func(doc model.AskApprovalDocument) *model.ArtifactApproval {
		t.Helper()
		read := apitest.ReadDocument(t, handler, doc.ArtifactID)
		if read.ID != doc.ArtifactID || read.Approval == nil {
			t.Fatalf("GET /api/v1/artifacts/%s answered %s with approval %+v", doc.ArtifactID, read.ID, read.Approval)
		}
		return read.Approval
	}
	checkParentReview := func(where string, approval *model.ArtifactApproval, review model.ArtifactReview) {
		t.Helper()
		if approval.Kind != "parent_owner" || approval.LatestVersion != review.Version ||
			approval.Version == nil || *approval.Version != review.Version ||
			!reflect.DeepEqual(approval.By, &review.Actor) ||
			approval.At == nil || *approval.At != review.CreatedAt.UTC().Format(time.RFC3339Nano) ||
			!reflect.DeepEqual(approval.ContentSHA256, review.ContentSHA256) {
			t.Errorf("%s for %s = %+v, want the version, kind, actor, time and checksum of the parent review %+v", where, review.ArtifactID, approval, review)
		}
	}
	parentReviews := make([]model.ArtifactReview, len(documents))
	for i, doc := range documents {
		reviews := apitest.ListReviews(t, handler, doc.ArtifactID)
		if len(reviews) != 1 || reviews[0].State != "approved" || reviews[0].Kind != "parent_owner" ||
			reviews[0].Version != doc.Version || reviews[0].Actor.Kind != "session" || reviews[0].Actor.ID != apitest.BrokerTestSession ||
			!reviews[0].Actor.Proven || reviews[0].CreatedAt.IsZero() || core.DerefForTest(reviews[0].ContentSHA256) == "" {
			t.Fatalf("reviews of %s = %+v, want the parent architect's approval of v%d", doc.Name, reviews, doc.Version)
		}
		parentReviews[i] = reviews[0]
		if approval := currentApproval(doc); approval.State != "approved" || approval.AskID != nil {
			t.Fatalf("GET %s before the request = %+v, want approved without an ask", doc.Name, approval)
		}
	}

	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+child.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "include_verification": true})
	apitest.RequireTaken(t, "open a person approval request for both documents", requested, http.StatusCreated)
	reply := apitest.DecodeBody[api.ApprovalRequestResponseForTest](t, requested)
	if reply.Ask == nil || reply.Ask.ID == "" {
		t.Fatalf("approval request opened no ask: %s", requested.Body)
	}
	open := requireOpenChildApprovalRequest(t, handler, reply.Ask.ID, child.Key, documents...)
	if open.WaitingOn != "human" || open.WaitingOnPerson != "alice" {
		t.Fatalf("approval request waits on %q (%q), want Alice", open.WaitingOn, open.WaitingOnPerson)
	}
	if reply.Approval.State != "awaiting" || core.DerefForTest(reply.Approval.AskID) != open.ID || reply.Approval.WaitingOn != "human" {
		t.Fatalf("request reply approval = %+v, want awaiting Alice on ask %s", reply.Approval, open.ID)
	}
	checkParentReview("request reply approval", &reply.Approval.ArtifactApproval, parentReviews[0])
	for i, doc := range documents {
		approval := currentApproval(doc)
		if approval.State != "awaiting" || core.DerefForTest(approval.AskID) != open.ID || approval.WaitingOn != "human" ||
			!slices.Equal(approval.Documents, documents) {
			t.Errorf("GET /api/v1/artifacts/%s (%s) with the open request: state=%q ask_id=%q waiting_on=%q documents=%+v, want awaiting on ask %s for %+v",
				doc.ArtifactID, doc.Name, approval.State, core.DerefForTest(approval.AskID), approval.WaitingOn, approval.Documents, open.ID, documents)
		}
		checkParentReview("GET approval with the open request", approval, parentReviews[i])
	}

	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+open.ID+"/answer",
		map[string]any{"selected": []string{"Approve"}, "expected_edited_at": open.EditedAt}, "alice")
	apitest.RequireTaken(t, "Alice approves both requested versions", answered, http.StatusOK)
	requireAliceAnsweredChildApproval(t, testserver.ReadBlockAsk(t, handler, open.ID))
	for _, doc := range documents {
		approval := currentApproval(doc)
		if approval.State != "approved" || approval.Kind != "person" || approval.Version == nil || *approval.Version != doc.Version ||
			approval.By == nil || approval.By.Kind != "user" || approval.By.ID != "alice" ||
			approval.WaitingOn != "" || approval.RequestedBy != nil || len(approval.Documents) != 0 {
			t.Errorf("GET %s after the answer = %+v, want Alice's approval of v%d with no open request", doc.Name, approval, doc.Version)
		}
	}
}

func TestCarriedPersonApprovalDoesNotSettleACombinedRequestWithParentApproval(t *testing.T) {
	for _, tc := range []struct {
		name           string
		personApproved bool
	}{
		{name: "parent-approved Verification"},
		{name: "person-approved Verification", personApproved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewParentApprovalFixture(t)
			handler := f.Rig.Handler
			child := f.Child(t, f.ParentRequirementRef())
			specID := child.PrimaryArtifactID
			verification := f.Verification(t, child.Key, f.Check("read-check", apitest.ParentApprovalReadCheck))
			checkID := verification.Artifact.ID
			original := apitest.ReviewDocument(t, handler, specID, "alice", "approved", "")
			if original.Version != 1 || original.Kind != "person" || original.Actor.Kind != "user" || original.Actor.ID != "alice" {
				t.Fatalf("original spec approval = %+v, want Alice's approval of spec v1", original)
			}
			approvedText := testserver.VersionMarkdown(t, handler, specID, 1)
			uploadSpec := func(version int, text string) {
				t.Helper()
				response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/artifacts", map[string]any{
					"actor": apitest.SessionActor(), "name": "spec.md", "content": text, "precondition": apitest.UploadBase(t, handler, specID),
				})
				apitest.RequireTaken(t, "upload a new spec version", response, http.StatusCreated)
				uploaded := apitest.DecodeBody[apitest.UploadedArtifact](t, response)
				if uploaded.Artifact.ID != specID || uploaded.Version.Number != version {
					t.Fatalf("uploaded spec = %s v%d, want %s v%d", uploaded.Artifact.ID, uploaded.Version.Number, specID, version)
				}
			}
			uploadSpec(2, approvedText+"\nThe title is read once.\n")
			apitest.RequireNoCarry(t, handler, specID, 1, "stale")
			if tc.personApproved {
				// A person reviewing Verification after the request opens would answer the whole request.
				apitest.ReviewDocument(t, handler, checkID, "alice", "approved", "")
			}
			request := apitest.RequestApprovalWithVerification(t, handler, specID)
			specDoc := model.AskApprovalDocument{ArtifactID: specID, Name: "spec.md", Version: 2, RequestedVersion: 2}
			checkDoc := model.AskApprovalDocument{ArtifactID: checkID, Name: "verification.md", Version: 1, RequestedVersion: 1}
			requireOpenChildApprovalRequest(t, handler, request.ID, child.Key, specDoc, checkDoc)
			if !tc.personApproved {
				apitest.RequireTaken(t, "parent approves only Verification", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken,
					map[string]any{"verification_version": 1}), http.StatusCreated)
				f.RequireReview(t, checkID, 1)
				requireOpenChildApprovalRequest(t, handler, request.ID, child.Key, specDoc, checkDoc)
			}

			uploadSpec(3, approvedText)
			if restored := testserver.VersionMarkdown(t, handler, specID, 3); restored != approvedText {
				t.Fatalf("restored spec v3 = %q, want the approved v1 text %q", restored, approvedText)
			}
			apitest.RequireReviewCarriedWith(t, handler, specID, 3, 1, apitest.RestoreSentence(1), &request.ID)
			if reviews := apitest.ListReviews(t, handler, specID); len(reviews) != 2 || reviews[0].Kind != "person" || reviews[1].ID != original.ID {
				t.Fatalf("spec reviews = %+v, want Alice's original approval and its person carry", reviews)
			}
			if tc.personApproved {
				requireAliceAnsweredChildApproval(t, testserver.ReadBlockAsk(t, handler, request.ID))
				return
			}

			specDoc.Version = 3
			requireOpenChildApprovalRequest(t, handler, request.ID, child.Key, specDoc, checkDoc)
			f.RequireReview(t, checkID, 1)
			apitest.ReviewDocument(t, handler, checkID, "alice", "approved", "")
			requireAliceAnsweredChildApproval(t, testserver.ReadBlockAsk(t, handler, request.ID))
			for _, doc := range []model.AskApprovalDocument{specDoc, checkDoc} {
				reviews := apitest.ListReviews(t, handler, doc.ArtifactID)
				if len(reviews) == 0 || reviews[0].Version != doc.Version || reviews[0].Kind != "person" ||
					reviews[0].State != "approved" || reviews[0].Actor.Kind != "user" || reviews[0].Actor.ID != "alice" ||
					reviews[0].CarriesVersion != nil || reviews[0].AskID == nil || *reviews[0].AskID != request.ID {
					t.Fatalf("reviews = %+v, want Alice's direct approval of %s v%d on the combined request", reviews, doc.Name, doc.Version)
				}
			}
		})
	}
}

func TestParentApprovalDoesNotReplaceThePersonsApprovalCardBaseline(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	handler := f.Rig.Handler
	child := f.Child(t, f.ParentRequirementRef())
	specID := child.PrimaryArtifactID
	person := apitest.ReviewDocument(t, handler, specID, "alice", "approved", "")
	if person.Version != 1 || person.Kind != "person" || person.Actor.Kind != "user" || person.Actor.ID != "alice" {
		t.Fatalf("original spec approval = %+v, want Alice's approval of spec v1", person)
	}
	approvedText := testserver.VersionMarkdown(t, handler, specID, 1)

	additional := fmt.Sprintf("\n:::requirement{#read-date}\nRead the date of an archive entry. [Parent requirement](%s)\n:::\n", f.ParentRequirementRef())
	apitest.AgentUploadAs(t, handler, child.Key, "spec.md", approvedText+additional, nil)
	apitest.RequireNoCarry(t, handler, specID, 1, "stale")
	apitest.RequireTaken(t, "parent approves the additional part of the archive read", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
		"spec_version": 2,
		"divides":      map[string]string{"read-date": f.ParentRequirementRef()},
	}), http.StatusCreated)
	reviews := apitest.ListReviews(t, handler, specID)
	if len(reviews) != 2 || reviews[0].Version != 2 || reviews[0].State != "approved" || reviews[0].Kind != "parent_owner" ||
		reviews[0].Actor.Kind != "session" || reviews[0].Actor.ID != apitest.BrokerTestSession || !reviews[0].Actor.Proven || reviews[1].ID != person.ID {
		t.Fatalf("spec reviews = %+v, want the parent's v2 approval and Alice's v1 approval", reviews)
	}

	request := apitest.RequestApproval(t, handler, specID)
	open := requireOpenChildApprovalRequest(t, handler, request.ID, child.Key,
		model.AskApprovalDocument{ArtifactID: specID, Name: "spec.md", Version: 2, RequestedVersion: 2})
	if open.WaitingOn != "human" || open.WaitingOnPerson != "alice" {
		t.Fatalf("approval request waits on %q (%q), want Alice", open.WaitingOn, open.WaitingOnPerson)
	}
	baseline := open.Approval.Approved
	if baseline == nil || baseline.Version != 1 || baseline.By.Kind != "user" || baseline.By.ID != "alice" ||
		!baseline.By.Proven || baseline.CarriesVersion != nil || baseline.At != person.CreatedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("approval card baseline = %+v, want Alice's direct approval of spec v1", baseline)
	}
	baselineText := testserver.VersionMarkdown(t, handler, open.Approval.ArtifactID, baseline.Version)
	if baselineText != approvedText || person.ContentSHA256 == nil || *person.ContentSHA256 != apitest.ContentHash(baselineText) {
		t.Fatalf("approval card baseline text = %q, want the text and hash Alice approved in spec v1 (%q)", baselineText, approvedText)
	}
}

func requireOpenChildApprovalRequest(t *testing.T, handler http.Handler, id, issueKey string, documents ...model.AskApprovalDocument) model.Ask {
	t.Helper()
	ask := testserver.ReadBlockAsk(t, handler, id)
	if ask.ID != id || ask.Kind != "approval" || ask.State != "open" || ask.Answer != nil || ask.Resolution != nil ||
		ask.Approval == nil || len(ask.Approval.Documents) != len(documents) {
		t.Fatalf("approval request %s = %+v, approval = %+v, want it open and unanswered for %+v", id, ask, ask.Approval, documents)
	}
	for index, want := range documents {
		got := ask.Approval.Documents[index]
		address := got.Address
		got.Address = nil
		slug := "verification-md"
		if want.Name == "spec.md" {
			slug = "spec"
		}
		if got != want || address == nil || address.IssueKey != issueKey || address.Project != "" || address.Slug != slug {
			t.Fatalf("request %s document %d = %+v at %+v, want %+v at %s/%s", id, index, got, address, want, issueKey, slug)
		}
	}
	return ask
}

func requireAliceAnsweredChildApproval(t *testing.T, ask model.Ask) {
	t.Helper()
	if ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" || !slices.Equal(ask.Answer.Selected, []string{"Approve"}) {
		t.Fatalf("approval request %s = %q, answer = %+v, want Approve by Alice", ask.ID, ask.State, ask.Answer)
	}
}
