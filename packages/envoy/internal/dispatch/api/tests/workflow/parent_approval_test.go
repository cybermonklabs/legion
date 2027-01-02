//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	parentApprovalDraftCheck = "The read returns 204."
)

func TestParentApprovalPinsTheChildVersionsWithoutAnAsk(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child, verification := f.ChildWithParentApprovals(t)

	wantVersions := map[string]int{child.PrimaryArtifactID: 1, verification.Artifact.ID: 2}
	for artifactID, version := range wantVersions {
		f.RequireReview(t, artifactID, version)
	}
	f.RequireReviewHistory(t, child.Key, wantVersions)
	events := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/issues/"+child.Key+"/events", nil, "alice")
	apitest.RequireTaken(t, "read the child's events", events, http.StatusOK)
	for _, event := range apitest.DecodeBody[[]core.ScopedEvent](t, events) {
		if event.Type != "artifact.approved" {
			continue
		}
		served, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatalf("encode the served approval event: %v", err)
		}
		var payload model.ArtifactReviewEventPayload
		if err := json.Unmarshal(served, &payload); err != nil {
			t.Fatalf("read approval event: %v", err)
		}
		if want, ok := wantVersions[payload.ArtifactID]; !ok || payload.Version != want ||
			payload.Kind != "parent_owner" || payload.Actor.Kind != "session" || payload.Actor.ID != apitest.BrokerTestSession ||
			payload.ContentSHA256.Value == nil || payload.ParentIssueKey == nil || *payload.ParentIssueKey != f.Parent.Key {
			t.Fatalf("unexpected approval event: %s", served)
		}
		delete(wantVersions, payload.ArtifactID)
	}
	if len(wantVersions) != 0 {
		t.Fatalf("reviews emitted no artifact.approved event for %v", wantVersions)
	}
	f.RequireNoAsk(t, child.Key)

	draft := f.Verification(t, child.Key, f.Check("carried", parentApprovalDraftCheck))
	if draft.Artifact.ID != verification.Artifact.ID || draft.Version.Number != 3 {
		t.Fatalf("later draft = %s v%d, want %s v3", draft.Artifact.ID, draft.Version.Number, verification.Artifact.ID)
	}
	document := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/artifacts/"+draft.Artifact.ID, nil, "alice")
	apitest.RequireTaken(t, "read the drafted document", document, http.StatusOK)
	approval := apitest.DecodeBody[documentkit.ArtifactRead](t, document).Approval
	if approval == nil || approval.State != "stale" || approval.LatestVersion != 3 || approval.Version == nil || *approval.Version != 2 {
		t.Fatalf("approval after the draft = %+v, want approved v2 beneath draft v3", approval)
	}
	f.RequireReview(t, draft.Artifact.ID, 2)
	f.RequireNoAsk(t, child.Key)

	checks := testserver.ReadChecksV2(t, f.Rig.Handler, child.Key).Checks
	if len(checks) != 1 || checks[0].BlockID != "carried" || checks[0].Version != 2 || checks[0].Text != apitest.ParentApprovalReadCheck {
		t.Fatalf("checks after the draft = %+v, want only the approved v2 check", checks)
	}
}

func TestTheFormerParentApprovalDoesNotAuthorizeTheChild(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	f.Verification(t, child.Key, f.Check("new-check", apitest.ParentApprovalReadCheck))
	input := map[string]any{
		"spec_version": 1, "verification_version": 1,
		"divides": map[string]string{"read-title": f.ParentRequirementRef()},
	}
	apitest.RequireTaken(t, "the original parent approves the child",
		f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), http.StatusCreated)
	f.Verification(t, child.Key, f.Check("new-check", parentApprovalDraftCheck))

	newParent := apitest.AsOfIssue(t, f.Rig.Handler, map[string]any{"project": apitest.BrokerTestProject, "title": "Report the archive location"})
	changed := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": newParent.Key}, "alice")
	apitest.RequireTaken(t, "move the approved child under a different parent", changed, http.StatusOK)
	checks := testserver.ReadChecksV2(t, f.Rig.Handler, child.Key).Checks
	if len(checks) != 1 || checks[0].Version != 2 || checks[0].Text != parentApprovalDraftCheck {
		t.Fatalf("checks after changing the parent = %+v, want latest v2, not the former parent's v1", checks)
	}
	ask := apitest.RequestApproval(t, f.Rig.Handler, child.PrimaryArtifactID)
	if ask.Approval.Version != 1 || ask.Approval.RequestedVersion != 1 {
		t.Fatalf("approval request after changing the parent = %+v, want a person to review spec v1", ask)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnApprovalThatWaitedIsJudgedByTheParentThatItsIssueHasThen(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	verification := f.Verification(t, child.Key, f.Check("new-check", apitest.ParentApprovalReadCheck))
	newParent := apitest.AsOfIssue(t, f.Rig.Handler, map[string]any{"project": apitest.BrokerTestProject, "title": "Report the archive location"})
	f.PublishArchitect(t, newParent.Key, apitest.ParentApprovalChildSession)
	holder := apitest.HoldKeyOwner(t, f.Rig.Database, child.Key)
	defer holder.Release()
	wait := func(what string, send func(handler http.Handler) *httptest.ResponseRecorder) <-chan *httptest.ResponseRecorder {
		t.Helper()
		handler, pid := testserver.OneConnectionHandler(t, f.Rig.Deps)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- send(handler) }()
		if answer, early := storetest.WaitForQueuedBehind(t, holder.Tx, pid, answered); early {
			t.Fatalf("%s answered %d %s before it waited for %s", what, answer.Code, answer.Body, child.Key)
		}
		return answered
	}
	approval := func(token string) func(handler http.Handler) *httptest.ResponseRecorder {
		return func(handler http.Handler) *httptest.ResponseRecorder {
			beside, rig := f, *f.Rig
			rig.Handler, beside.Rig = handler, &rig
			return beside.Approve(t, child.Key, token, map[string]any{"verification_version": 1})
		}
	}

	moved := wait("the move under another parent", func(handler http.Handler) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": newParent.Key}, "alice")
	})
	former := wait("the approval by the former parent's architect", approval(apitest.ParentApprovalOwnerToken))
	present := wait("the approval by the new parent's architect", approval(apitest.ParentApprovalChildToken))
	holder.Release()

	apitest.RequireTaken(t, "the move under another parent", testwait.Receive(t, "the move under another parent", moved), http.StatusOK)
	refused := testwait.Receive(t, "the approval by the former parent's architect", former)
	apitest.RequireTaken(t, "the approval by the former parent's architect", refused, http.StatusForbidden)
	if code, _ := testserver.RefusalOf(t, refused); code != "PARENT_APPROVER_REQUIRED" {
		t.Errorf("the former parent's architect is refused with %q, want PARENT_APPROVER_REQUIRED", code)
	}
	apitest.RequireTaken(t, "the approval by the new parent's architect",
		testwait.Receive(t, "the approval by the new parent's architect", present), http.StatusCreated)
	reviews := apitest.ListReviews(t, f.Rig.Handler, verification.Artifact.ID)
	if len(reviews) != 1 || reviews[0].Actor.ID != apitest.ParentApprovalChildSession || reviews[0].ParentIssueKey == nil || *reviews[0].ParentIssueKey != newParent.Key {
		t.Errorf("the reviews of the child's Verification are %+v, want only the one by the architect of %s", reviews, newParent.Key)
	}
	approved := 0
	for _, event := range apitest.IssueEvents(t, f.Rig.Handler, child.Key) {
		if event.Type == "artifact.approved" {
			approved++
		}
	}
	if approved != 1 {
		t.Errorf("the child has %d artifact.approved events, want one: a refused approval stores nothing", approved)
	}
}

func TestParentApprovalTakesNewChecksWithoutCarries(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	verification := f.Verification(t, child.Key, f.Check("new-check", "The read gives the entry's title."))
	apitest.RequireTaken(t, "parent approves the child's new check without carries", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
		"spec_version":         1,
		"verification_version": 1,
		"divides":              map[string]string{"read-title": f.ParentRequirementRef()},
	}), http.StatusCreated)
	f.RequireReview(t, child.PrimaryArtifactID, 1)
	f.RequireReview(t, verification.Artifact.ID, 1)
	f.RequireNoAsk(t, child.Key)
}

func TestTheParentCannotReplaceThePersonsReview(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	input := map[string]any{
		"spec_version": 1,
		"divides":      map[string]string{"read-title": f.ParentRequirementRef()},
	}
	approve := func(status int) {
		t.Helper()
		apitest.RequireTaken(t, "review the child's first spec", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), status)
	}
	approve(http.StatusCreated)
	approve(http.StatusOK)
	f.RequireReview(t, child.PrimaryArtifactID, 1)

	person := apitest.ReviewDocument(t, f.Rig.Handler, child.PrimaryArtifactID, "alice", "approved", "")
	approve(http.StatusOK)
	reviews := apitest.ListReviews(t, f.Rig.Handler, child.PrimaryArtifactID)
	if len(reviews) != 2 || reviews[0].ID != person.ID {
		t.Fatalf("parent retry replaced the person's approval: %+v", reviews)
	}
	request := apitest.ReviewDocument(t, f.Rig.Handler, child.PrimaryArtifactID, "alice", "changes_requested", "The title must be available in every supported locale.")
	approve(http.StatusConflict)
	reviews = apitest.ListReviews(t, f.Rig.Handler, child.PrimaryArtifactID)
	if len(reviews) != 3 || reviews[0].ID != request.ID {
		t.Fatalf("parent retry replaced the person's request for changes: %+v", reviews)
	}
	f.RequireNoAsk(t, child.Key)
}

func TestTheParentCannotApprovePastAPersonsRequestForChanges(t *testing.T) {
	for _, document := range []string{"spec", "verification"} {
		t.Run(document, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewParentApprovalFixture(t)
			child := f.Child(t, f.ParentRequirementRef())
			slug, field, artifactID := "spec.md", "spec_version", child.PrimaryArtifactID
			text := fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n", f.ParentRequirementRef())
			if document == "verification" {
				slug, field = "verification.md", "verification_version"
				text = f.Check("new-check", apitest.ParentApprovalReadCheck)
				artifactID = f.Verification(t, child.Key, text).Artifact.ID
			}
			rejected := apitest.ReviewDocument(t, f.Rig.Handler, artifactID, "alice", "changes_requested", "Keep this change for a person to review.")
			upload := func(text string, want int) {
				t.Helper()
				next := apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+child.Key, slug, text)
				if next.Artifact.ID != artifactID || next.Version.Number != want {
					t.Fatalf("uploaded %s v%d, want %s v%d", next.Artifact.ID, next.Version.Number, artifactID, want)
				}
			}
			upload(text+"\nThe second version changes only this sentence.\n", 2)
			input := map[string]any{field: 2}
			if document == "spec" {
				input["divides"] = map[string]string{"read-title": f.ParentRequirementRef()}
			}
			response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input)
			apitest.RequireTaken(t, "a prose-only edit cannot bypass the person's verdict", response, http.StatusConflict)
			if code, reason := testserver.RefusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" ||
				!strings.Contains(reason, artifactID) || !strings.Contains(reason, "version 1") {
				t.Fatalf("refusal = %s: %s, want the submitted document and person's v1 verdict", code, reason)
			}
			if reviews := apitest.ListReviews(t, f.Rig.Handler, artifactID); len(reviews) != 1 || reviews[0].ID != rejected.ID {
				t.Fatalf("parent refusal changed reviews: %+v", reviews)
			}
			f.RequireNoAsk(t, child.Key)

			person := apitest.ReviewDocument(t, f.Rig.Handler, artifactID, "alice", "approved", "")
			if person.Version != 2 {
				t.Fatalf("person approved v%d, want v2", person.Version)
			}
			upload(text+"\nThe third version changes only this sentence.\n", 3)
			input[field] = 3
			apitest.RequireTaken(t, "the parent can approve after a person's approval",
				f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), http.StatusCreated)
			if reviews := apitest.ListReviews(t, f.Rig.Handler, artifactID); len(reviews) != 3 ||
				reviews[0].Version != 3 || reviews[0].Kind != "parent_owner" {
				t.Fatalf("expected the parent to approve v3 after the person's approval of v2: %+v", reviews)
			}
		})
	}
}

func TestParentApprovalDoesNotApproveAnotherProjectsRoot(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	apitest.CreateTestProject(t, f.Rig.Handler, "OTHER")
	child := apitest.AsOfIssue(t, f.Rig.Handler, map[string]any{
		"project": "OTHER", "title": "Read the archive title", "parent": f.Parent.Key,
		"spec": ":::requirement{#read-title}\nRead the archive title.\n:::\n",
	})
	response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
		"spec_version": 1, "divides": map[string]string{"read-title": f.ParentRequirementRef()},
	})
	apitest.RequireTaken(t, "a parent cannot approve a root of another project", response, http.StatusConflict)
	if code, _ := testserver.RefusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" {
		t.Fatalf("cross-project root refusal = %q", code)
	}
	if reviews := apitest.ListReviews(t, f.Rig.Handler, child.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("the cross-project refusal wrote reviews: %+v", reviews)
	}
	f.RequireNoAsk(t, child.Key)
	person := apitest.ReviewDocument(t, f.Rig.Handler, child.PrimaryArtifactID, "alice", "approved", "")
	if person.Kind != "person" || person.Version != 1 || person.State != "approved" {
		t.Fatalf("a person could not approve the other project's root: %+v", person)
	}
}

func TestParentApprovalReportsAnOldVersionAndTakesTheCurrentOne(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	first := f.Verification(t, child.Key, f.Check("check", apitest.ParentApprovalReadCheck))
	next := f.Verification(t, child.Key, f.Check("check", parentApprovalDraftCheck))
	if next.Artifact.ID != first.Artifact.ID || next.Version.Number != 2 {
		t.Fatalf("second upload = %+v, want v2 of %s", next, first.Artifact.ID)
	}
	old := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{"verification_version": 1})
	requireParentApprovalNotice(t, old, first.Artifact.ID, "version 2")
	if reviews := apitest.ListReviews(t, f.Rig.Handler, first.Artifact.ID); len(reviews) != 0 {
		t.Fatalf("the old version received a review: %+v", reviews)
	}
	apitest.RequireTaken(t, "approve the current version", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken,
		map[string]any{"verification_version": 2}), http.StatusCreated)
	f.RequireReview(t, first.Artifact.ID, 2)
}

func TestParentApprovalReportsAMissingDocumentAndTakesItWhenPublished(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	input := map[string]any{
		"spec_version": 1, "verification_version": 1,
		"divides": map[string]string{"read-title": f.ParentRequirementRef()},
	}
	requireParentApprovalNotice(t, f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), child.Key, "Verification")
	if reviews := apitest.ListReviews(t, f.Rig.Handler, child.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("the missing Verification left a partial spec approval: %+v", reviews)
	}
	verification := f.Verification(t, child.Key, f.Check("new-check", apitest.ParentApprovalReadCheck))
	apitest.RequireTaken(t, "approve the same versions once Verification exists",
		f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), http.StatusCreated)
	f.RequireReview(t, child.PrimaryArtifactID, 1)
	f.RequireReview(t, verification.Artifact.ID, 1)
}

func TestParentApproveASpecWithNoPriorOrNewRequirements(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := apitest.AsOfIssue(t, f.Rig.Handler, map[string]any{
		"project": apitest.BrokerTestProject, "title": "Describe archive terminology", "parent": f.Parent.Key,
		"spec": "This document provides context. It adds no requirements.\n",
	})
	apitest.RequireTaken(t, "approve context that adds and removes no requirements",
		f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{"spec_version": 1}), http.StatusCreated)
	f.RequireReview(t, child.PrimaryArtifactID, 1)

	required := f.Child(t, f.ParentRequirementRef())
	person := apitest.ReviewDocument(t, f.Rig.Handler, required.PrimaryArtifactID, "alice", "approved", "")
	next := apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+required.Key, "spec.md", "# Context\n\nThe requirement was removed.\n")
	refused := f.Approve(t, required.Key, apitest.ParentApprovalOwnerToken, map[string]any{"spec_version": next.Version.Number})
	apitest.RequireTaken(t, "a version with no requirements still cannot remove approved work", refused, http.StatusConflict)
	if code, reason := testserver.RefusalOf(t, refused); code != "PARENT_APPROVAL_NEEDS_PERSON" || !strings.Contains(reason, "read-title") {
		t.Fatalf("requirement removal = %s: %s", code, reason)
	}
	if reviews := apitest.ListReviews(t, f.Rig.Handler, required.PrimaryArtifactID); len(reviews) != 1 || reviews[0].ID != person.ID {
		t.Fatalf("the refusal changed the person's review: %+v", reviews)
	}
}

func TestParentApprovalTakesANewCheckWithTheSameLocalID(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	verification := f.Verification(t, child.Key, f.Check("carried", "The response includes the archive title."))
	apitest.RequireTaken(t, "approve a new check whose ID coincides with one in another document",
		f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{"verification_version": 1}), http.StatusCreated)
	f.RequireReview(t, verification.Artifact.ID, 1)
}

func TestParentApprovalTakesNonWeakerChangesToExistingChecks(t *testing.T) {
	withMarks := func(text string) string {
		return strings.Replace(text, "}\n", ` subject="production" program="dispatch"}`+"\n", 1)
	}
	t.Run("child check", func(t *testing.T) {
		t.Parallel()
		f := testserver.NewParentApprovalFixture(t)
		child := f.Child(t, f.ParentRequirementRef())
		text := f.Check("read-check", apitest.ParentApprovalReadCheck)
		first := f.Verification(t, child.Key, text)
		apitest.RequireTaken(t, "parent approves the initial check",
			f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{"verification_version": 1}), http.StatusCreated)
		next := f.Verification(t, child.Key, withMarks(text))
		apitest.RequireTaken(t, "adding proof marks leaves the child's approved assertion unchanged",
			f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{"verification_version": next.Version.Number}), http.StatusCreated)
		reviews := apitest.ListReviews(t, f.Rig.Handler, first.Artifact.ID)
		if len(reviews) != 2 || reviews[0].Version != 2 || reviews[0].Kind != "parent_owner" {
			t.Fatalf("the marked check should have one new parent review: %+v", reviews)
		}
	})
	t.Run("carried parent check", func(t *testing.T) {
		t.Parallel()
		f := testserver.NewParentApprovalFixture(t)
		child := f.Child(t, f.ParentRequirementRef())
		verification := f.Verification(t, child.Key, withMarks(f.Check("read-check", apitest.ParentApprovalReadCheck)))
		apitest.RequireTaken(t, "the child keeps the parent assertion and adds proof marks",
			f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
				"verification_version": 1, "carries": map[string]string{"read-check": f.ParentCheckRef()},
			}), http.StatusCreated)
		f.RequireReview(t, verification.Artifact.ID, 1)
	})
}

func requireParentApprovalNotice(t *testing.T, response *httptest.ResponseRecorder, parts ...string) {
	t.Helper()
	apitest.RequireTaken(t, "report why no approval was recorded", response, http.StatusOK)
	answer := apitest.DecodeBody[struct {
		Reviews []model.ArtifactReview `json:"reviews"`
		Notice  string                 `json:"notice"`
	}](t, response)
	if len(answer.Reviews) != 0 || answer.Notice == "" {
		t.Fatalf("expected a notice with no review: %+v", answer)
	}
	for _, part := range parts {
		if !strings.Contains(answer.Notice, part) {
			t.Fatalf("expected the notice to name %q: %s", part, answer.Notice)
		}
	}
}

func TestRestoringApprovedTextDoesNotCarryAParentReview(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	approved := f.Check("check", apitest.ParentApprovalReadCheck)
	first := f.Verification(t, child.Key, approved)
	apitest.RequireTaken(t, "approve the original Verification text", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken,
		map[string]any{"verification_version": 1}), http.StatusCreated)
	f.Verification(t, child.Key, f.Check("check", parentApprovalDraftCheck))
	restored := f.Verification(t, child.Key, approved)
	if restored.Artifact.ID != first.Artifact.ID || restored.Version.Number != 3 {
		t.Fatalf("restored text = %s v%d, want a new version v3 of %s", restored.Artifact.ID, restored.Version.Number, first.Artifact.ID)
	}
	f.RequireReview(t, first.Artifact.ID, 1)
}

const parentApprovalQueueNote = "Queue the pull request once the check passes.\n"

// requireParentApprovalCarried asserts that the document reads approved at version, by the
// parent's approval of approvedVersion carried to it, with no ask and no review asked of anyone.
func requireParentApprovalCarried(t *testing.T, handler http.Handler, parent, artifactID string, approvedVersion, version int) {
	t.Helper()
	approval := apitest.ReadApproval(t, handler, artifactID).Approval
	if approval == nil || approval.State != "approved" || approval.LatestVersion != version || approval.Version == nil || *approval.Version != version {
		t.Fatalf("approval of %s = %+v, want approved at its latest version %d", artifactID, approval, version)
	}
	reviews := apitest.ListReviews(t, handler, artifactID)
	if len(reviews) == 0 {
		t.Fatalf("%s holds no review, want the parent's approval carried to v%d", artifactID, version)
	}
	carried := reviews[0]
	if carried.Version != version || carried.State != "approved" || carried.Kind != "parent_owner" || carried.AskID != nil ||
		carried.CarriesVersion == nil || *carried.CarriesVersion != approvedVersion ||
		carried.ParentIssueKey == nil || *carried.ParentIssueKey != parent {
		t.Fatalf("newest review of %s = %+v, want the parent's approval of v%d carried to v%d", artifactID, carried, approvedVersion, version)
	}
}

func TestAParentApprovalCarriesOverARenamedTestAndMovedQueueInstructions(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	approved := f.Check("read-check", apitest.ParentApprovalReadCheck)
	renamed := strings.Replace(approved, `run="Read the archive entry."`, `run="Run the renamed archive entry test."`, 1)
	if renamed == approved {
		t.Fatalf("the fixture check holds no run to rename: %s", approved)
	}
	first := f.Verification(t, child.Key, parentApprovalQueueNote+"\n"+approved)
	apitest.RequireTaken(t, "parent approves the Verification", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken,
		map[string]any{"verification_version": 1}), http.StatusCreated)

	for _, edit := range []struct {
		name, text string
		version    int
	}{
		{"the check's run names a renamed test", parentApprovalQueueNote + "\n" + renamed, 2},
		{"the queue instructions move below the check", renamed + "\n" + parentApprovalQueueNote, 3},
	} {
		next := f.Verification(t, child.Key, edit.text)
		if next.Artifact.ID != first.Artifact.ID || next.Version.Number != edit.version {
			t.Fatalf("%s: upload = %s v%d, want %s v%d", edit.name, next.Artifact.ID, next.Version.Number, first.Artifact.ID, edit.version)
		}
		requireParentApprovalCarried(t, f.Rig.Handler, f.Parent.Key, first.Artifact.ID, 1, edit.version)
		if reviews := apitest.ListReviews(t, f.Rig.Handler, first.Artifact.ID); len(reviews) != edit.version {
			t.Fatalf("%s: reviews = %+v, want the parent's approval and one carry for each later version", edit.name, reviews)
		}
		f.RequireNoAsk(t, child.Key)
	}

	weaker := f.Verification(t, child.Key, strings.Replace(f.Check("read-check", parentApprovalDraftCheck), `run="Read the archive entry."`, `run="Run the weaker test."`, 1)+"\n"+parentApprovalQueueNote)
	approval := apitest.ReadApproval(t, f.Rig.Handler, first.Artifact.ID).Approval
	if weaker.Version.Number != 4 || approval == nil || approval.State != "stale" || approval.Version == nil || *approval.Version != 3 {
		t.Fatalf("approval after a version that renames the test and changes the check's words = %+v (v%d), want v3 approved beneath v4", approval, weaker.Version.Number)
	}
	response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{"verification_version": 4})
	apitest.RequireTaken(t, "a changed check still needs a person beside a renamed test", response, http.StatusConflict)
	if code, _ := testserver.RefusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" {
		t.Fatalf("parent approval of the changed check returned %q, want PARENT_APPROVAL_NEEDS_PERSON", code)
	}
	if reviews := apitest.ListReviews(t, f.Rig.Handler, first.Artifact.ID); len(reviews) != 3 || reviews[0].Version != 3 {
		t.Fatalf("reviews after the refusal = %+v, want the parent's approval carried to v3 alone", reviews)
	}
}

func TestAParentApprovalCarriesOverMovedSpecProseAndNotAChangedRequirement(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	requirement := fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n", f.ParentRequirementRef())
	const prose = "## Queue\n\nQueue the pull request once its checks pass.\n"
	upload := func(text string, version int) {
		t.Helper()
		next := apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+child.Key, "spec.md", text)
		if next.Artifact.ID != child.PrimaryArtifactID || next.Version.Number != version {
			t.Fatalf("spec upload = %s v%d, want %s v%d", next.Artifact.ID, next.Version.Number, child.PrimaryArtifactID, version)
		}
	}
	upload(prose+"\n"+requirement, 2)
	apitest.RequireTaken(t, "parent approves the spec", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
		"spec_version": 2, "divides": map[string]string{"read-title": f.ParentRequirementRef()},
	}), http.StatusCreated)

	upload(requirement+"\n"+prose, 3)
	requireParentApprovalCarried(t, f.Rig.Handler, f.Parent.Key, child.PrimaryArtifactID, 2, 3)
	f.RequireNoAsk(t, child.Key)

	upload(strings.Replace(requirement, "Read the title of an archive entry.", "Read the title and the date of an archive entry.", 1)+"\n"+prose, 4)
	approval := apitest.ReadApproval(t, f.Rig.Handler, child.PrimaryArtifactID).Approval
	if approval == nil || approval.State != "stale" || approval.LatestVersion != 4 || approval.Version == nil || *approval.Version != 3 {
		t.Fatalf("approval after a changed requirement = %+v, want v3 approved beneath v4", approval)
	}
	if reviews := apitest.ListReviews(t, f.Rig.Handler, child.PrimaryArtifactID); len(reviews) != 2 {
		t.Fatalf("reviews after a changed requirement = %+v, want the parent's approval and its carry to v3 alone", reviews)
	}
}

const parentApprovalQuestion = ":::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"

func TestAParentApprovalStaysOverAnAnswerToAQuestionOfTheSpec(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child, region := f.ChildWithAQuestion(t, parentApprovalQuestion)
	f.ApproveSpec(t, child.Key, 2)

	apitest.AnswerDecisionBlock(t, f.Rig.Handler, region, "alice", []string{"East"}, "", nil)
	testserver.AwaitSettled(t, f.Rig.Database, child.PrimaryArtifactID)
	if answered := testserver.VersionMarkdown(t, f.Rig.Handler, child.PrimaryArtifactID, 3); !strings.Contains(answered, ` state="answered" answered_by="alice"`) {
		t.Fatalf("version 3 reads\n%s\nwant the answer's own version, which holds its state", answered)
	}
	requireParentApprovalCarried(t, f.Rig.Handler, f.Parent.Key, child.PrimaryArtifactID, 2, 3)
}

func TestADocumentKeepsItsVersionAndApprovalWhereATextLacksTheStateOfItsQuestion(t *testing.T) {
	t.Parallel()
	for _, approver := range []string{"a person", "the architect of the parent"} {
		for _, place := range []string{"the live text", "the newest version"} {
			t.Run(approver+" approved it, and "+place+" lacks the state", func(t *testing.T) {
				t.Parallel()
				f := testserver.NewParentApprovalFixture(t)
				handler, database := f.Rig.Handler, f.Rig.Database
				child, region := f.ChildWithAQuestion(t, parentApprovalQuestion)
				document := child.PrimaryArtifactID
				apitest.AnswerDecisionBlock(t, handler, region, "alice", []string{"East"}, "", nil)
				testserver.AwaitSettled(t, database, document)
				if approver == "a person" {
					apitest.ApproveVersion(t, handler, document, "alice", 3)
				} else {
					f.ApproveSpec(t, child.Key, 3)
				}
				withState := testserver.VersionMarkdown(t, handler, document, 3)
				if place == "the live text" {
					takeQuestionStatesOffTheStoredText(t, f.Rig, document)
				} else {
					apitest.StoreAsTheLatestVersion(t, database, document, pmdoc.WithoutAskState(withState))
					if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set created_at = now() + interval '5 minutes' where artifact_id = $1 and number = 3`, document); err != nil {
						t.Fatalf("store version 3 as one saved long after the answer: %v", err)
					}
				}
				requireHeld := func(when string) {
					t.Helper()
					text := apitest.DecodeBody[documentkit.ArtifactText](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/text", nil, "alice"))
					version := 0
					if text.Version != nil {
						version = *text.Version
					}
					if version != 3 || text.Unsettled {
						t.Errorf("%s the text is read as version %d, unsettled %t, want version 3, unchanged since:\n%s", when, version, text.Unsettled, text.Markdown)
					}
					approval := apitest.ReadApproval(t, handler, document).Approval
					if approval == nil || approval.State != "approved" || approval.LatestVersion != 3 {
						t.Errorf("%s the approval reads as %+v, want version 3 approved, the latest", when, approval)
					}
					if repairs := apitest.IssueEventsOfType(t, handler, child.Key, "block.repaired"); len(repairs) > 0 {
						t.Errorf("%s the issue holds the events %+v, want no repair of a question", when, repairs)
					}
				}
				requireHeld("before a save")
				commented := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/comments",
					map[string]any{"body": "Its mark is the only change.", "anchor": map[string]string{"artifact": "spec", "quote": "Read the title of an archive entry."}}, "alice")
				apitest.RequireTaken(t, "comment on the spec", commented, http.StatusCreated)
				testserver.AwaitSettled(t, database, document)
				requireHeld("after a save of the same words")

				edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{
					"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": "One more paragraph.\n"}},
					"actor": apitest.SessionActor(), "summary": "Add a paragraph",
				})
				apitest.RequireTaken(t, "edit the spec", edited, http.StatusOK)
				testserver.AwaitSettled(t, database, document)
				var changed []string
				var diff string
				if err := database.Pool.QueryRow(t.Context(), `
					select coalesce((select array_agg(block_id) from document_blocks where artifact_id = $1 and type = 'ask' and changed_version > 3), '{}'),
						(select payload->>'diff' from events where issue_key = $2 and type = 'artifact.version' order by seq desc limit 1)`,
					document, child.Key).Scan(&changed, &diff); err != nil {
					t.Fatalf("read what the edit changed: %v", err)
				}
				if len(changed) > 0 {
					t.Errorf("after the edit the questions %v count as changed, want none", changed)
				}
				if !strings.Contains(diff, "+One more paragraph.") || strings.Contains(diff, "answered") {
					t.Errorf("the event of the named version shows\n%s\nwant the new paragraph alone", diff)
				}
			})
		}
	}
}

func takeQuestionStatesOffTheStoredText(t *testing.T, rig *testserver.BrokerTokenRig, document string) {
	t.Helper()
	testserver.CorruptDocument(t, rig.Database, rig.Deps, document, func(ctx context.Context, database *store.Store, artifactID string) error {
		return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			tree, err := pmdoc.ReadInTransaction(transaction, fragment)
			if err != nil {
				return err
			}
			taken := 0
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				for _, name := range pmdoc.ServerAttributesInMarkdown(node.Type) {
					if _, held := node.Attrs.Block[name]; held {
						delete(node.Attrs.Block, name)
						taken++
					}
				}
				return true
			})
			if taken == 0 {
				return errors.New("the stored text holds no state of a question to take off")
			}
			return pmdoc.Update(transaction, fragment, tree)
		})
	})
}

func TestParentApprovalJSONRequiresAValidShape(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	review := f.Verification(t, child.Key, f.Check("check", apitest.ParentApprovalReadCheck))
	links := map[string]string{"read-title": f.ParentRequirementRef()}
	for _, input := range []map[string]any{
		{},
		{"spec_version": 0, "verification_version": 1},
		{"spec_version": -1},
		{"spec_version": nil, "verification_version": 1},
		{"spec_version": 1, "divides": nil},
		{"spec_version": 1, "divides": map[string]any{"read-title": nil}},
		{"verification_version": "1"},
		{"verification_version": 1, "divides": map[string]string{}},
		{"spec_version": 1, "divides": links, "carries": map[string]string{}},
		{"verification_version": 1, "divides": links},
	} {
		bad := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input)
		apitest.RequireTaken(t, "the request shape does not describe document versions and maps", bad, http.StatusBadRequest)
		if code, _ := testserver.RefusalOf(t, bad); code != "INVALID_JSON" {
			t.Fatalf("invalid document input %v returned %q, want INVALID_JSON", input, code)
		}
	}
	for _, artifactID := range []string{child.PrimaryArtifactID, review.Artifact.ID} {
		if reviews := apitest.ListReviews(t, f.Rig.Handler, artifactID); len(reviews) != 0 {
			t.Fatalf("the rejected input wrote reviews: %+v", reviews)
		}
	}
	apitest.RequireTaken(t, "the same map with the child spec version", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken,
		map[string]any{"spec_version": 1, "divides": links, "verification_version": 1,
			"carries": map[string]string{}}), http.StatusCreated)
	f.RequireReview(t, child.PrimaryArtifactID, 1)
	f.RequireReview(t, review.Artifact.ID, 1)
}

func TestParentApprovalOpenAPIDescribesItsRequiredShape(t *testing.T) {
	t.Parallel()
	schema, err := testserver.NewTourContract(t).CompileAt("components", "schemas", "ParentApprovalInput")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		body string
		want bool
	}{
		{`{}`, false},
		{`{"spec_version":0,"verification_version":1}`, false},
		{`{"verification_version":1,"divides":{}}`, false},
		{`{"spec_version":1,"carries":{}}`, false},
		{`{"spec_version":1,"divides":null}`, false},
		{`{"spec_version":1,"divides":{"requirement":null}}`, false},
		{`{"spec_version":1}`, true},
		{`{"verification_version":1}`, true},
		{`{"spec_version":1,"verification_version":2,"divides":{},"carries":{}}`, true},
	} {
		var body any
		if err := json.Unmarshal([]byte(test.body), &body); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(body); (err == nil) != test.want {
			t.Errorf("schema validates %s with %v; want accepted=%t", test.body, err, test.want)
		}
	}
}

func TestParentApprovalRefusesANonOwnerWithoutWriting(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	verification := f.Verification(t, child.Key, f.Check("new-check", "The read gives the entry's title."))
	f.PublishArchitect(t, child.Key, apitest.ParentApprovalChildSession)
	before := len(apitest.IssueEvents(t, f.Rig.Handler, child.Key))
	wrong := f.Approve(t, child.Key, apitest.ParentApprovalChildToken, map[string]any{
		"spec_version":         1,
		"verification_version": 1,
		"divides":              map[string]string{"read-title": f.ParentRequirementRef()},
	})
	apitest.RequireTaken(t, "the child's architect tries to approve its own issue", wrong, http.StatusForbidden)
	if code, _ := testserver.RefusalOf(t, wrong); code != "PARENT_APPROVER_REQUIRED" {
		t.Fatalf("approval from a different architect returned %q", code)
	}
	for _, artifactID := range []string{child.PrimaryArtifactID, verification.Artifact.ID} {
		if reviews := apitest.ListReviews(t, f.Rig.Handler, artifactID); len(reviews) != 0 {
			t.Errorf("non-owner left reviews of %s: %+v", artifactID, reviews)
		}
	}
	if after := len(apitest.IssueEvents(t, f.Rig.Handler, child.Key)); after != before {
		t.Errorf("non-owner changed the child's event count from %d to %d", before, after)
	}
	f.RequireNoAsk(t, child.Key)
	apitest.RequireTaken(t, "the parent architect approves the same child", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
		"spec_version": 1, "verification_version": 1,
		"divides": map[string]string{"read-title": f.ParentRequirementRef()},
	}), http.StatusCreated)
	f.RequireReview(t, child.PrimaryArtifactID, 1)
}

func TestParentApprovalRequiresAProvenPublicationOfTheOwner(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	if apitest.ListedProvenSessions(t, f.Rig.Handler, apitest.BrokerTestProject) {
		t.Fatal("the fixture project must allow the shared credential to publish role holders")
	}
	child := f.Child(t, f.ParentRequirementRef())
	verification := f.Verification(t, child.Key, f.Check("new-check", "The read gives the entry's title."))
	path := "/api/v2/issues/" + f.Parent.Key + "/role-holder-session-set"
	holders := testserver.ParentApprovalArchitectHolder(f.Parent.Key, apitest.BrokerTestSession)
	republished := apitest.BearerRequest(t, f.Rig.Handler, http.MethodPut, path, map[string]any{
		"holders": holders,
		"actor":   apitest.DaemonSessionOf(apitest.BrokerTestProject),
	})
	apitest.RequireTaken(t, "republish the same parent architect using the shared credential", republished, http.StatusOK)
	stored := testserver.ReadRoleHolderSessionSet(t, f.Rig.Handler, f.Parent.Key).Holders
	if len(stored) != 1 || stored[0].Role != "architect" || stored[0].Session != apitest.BrokerTestSession || stored[0].Claim != holders[0].Claim || !stored[0].WorksStep {
		t.Fatalf("shared publication changed the architect binding: %+v", stored)
	}

	input := map[string]any{
		"spec_version":         1,
		"verification_version": 1,
		"divides":              map[string]string{"read-title": f.ParentRequirementRef()},
	}
	before := len(apitest.IssueEvents(t, f.Rig.Handler, child.Key))
	apitest.RequireTaken(t, "the same proven session cannot approve after an unproven publication",
		f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), http.StatusForbidden)
	for _, artifactID := range []string{child.PrimaryArtifactID, verification.Artifact.ID} {
		if reviews := apitest.ListReviews(t, f.Rig.Handler, artifactID); len(reviews) != 0 {
			t.Errorf("unproven binding let the architect review %s: %+v", artifactID, reviews)
		}
	}
	if after := len(apitest.IssueEvents(t, f.Rig.Handler, child.Key)); after != before {
		t.Errorf("refused approval changed the child's event count from %d to %d", before, after)
	}
	f.RequireNoAsk(t, child.Key)

	f.PublishArchitect(t, f.Parent.Key, apitest.BrokerTestSession)
	apitest.RequireTaken(t, "publishing the same binding with the daemon's proven credential restores approval authority",
		f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), http.StatusCreated)
	f.RequireReview(t, child.PrimaryArtifactID, 1)
	f.RequireReview(t, verification.Artifact.ID, 1)
	f.RequireNoAsk(t, child.Key)
}

func TestParentApprovalReportsScopeOrWeakerChecksWithoutAsking(t *testing.T) {
	for _, name := range []string{
		"no approved serves link",
		"changed parent-carried check",
		"removed parent-carried check",
		"changed previous child check",
		"removed previous child check",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewParentApprovalFixture(t)
			serves := f.ParentRequirementRef()
			if name == "no approved serves link" {
				apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+f.Parent.Key, "spec.md",
					":::requirement{#read-entry}\nRead every archive entry.\n:::\n\n:::requirement{#unapproved}\nRead archived invoices.\n:::\n")
				serves = "dispatch://" + f.Parent.Key + "/spec#b-unapproved"
			}
			child := f.Child(t, serves)
			kept := f.Check("new-check", "The read gives the entry's title.")
			var text string
			input := map[string]any{
				"spec_version":         1,
				"verification_version": 1,
				"divides":              map[string]string{"read-title": serves},
			}
			var previousReview string
			switch name {
			case "no approved serves link":
				text = kept
			case "changed parent-carried check", "removed parent-carried check":
				text = kept
				if name == "changed parent-carried check" {
					text += "\n" + f.Check("carried", parentApprovalDraftCheck)
				}
				input["carries"] = map[string]string{"carried": f.ParentCheckRef()}
			case "changed previous child check", "removed previous child check":
				old := f.Verification(t, child.Key, kept+"\n"+f.Check("own-check", apitest.ParentApprovalReadCheck))
				previousReview = apitest.ReviewDocument(t, f.Rig.Handler, old.Artifact.ID, "alice", "approved", "").ID
				text = kept
				if name == "changed previous child check" {
					text += "\n" + f.Check("own-check", parentApprovalDraftCheck)
				}
				input["verification_version"] = 2
			}
			verification := f.Verification(t, child.Key, text)
			if verification.Version.Number != input["verification_version"].(int) {
				t.Fatalf("fixture Verification version = %d, request pins %v", verification.Version.Number, input["verification_version"])
			}
			response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input)
			apitest.RequireTaken(t, "report that a person must approve without asking them", response, http.StatusConflict)
			if code, _ := testserver.RefusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" {
				t.Fatalf("approval needing a person returned %q", code)
			}
			if reviews := apitest.ListReviews(t, f.Rig.Handler, child.PrimaryArtifactID); len(reviews) != 0 {
				t.Errorf("refusal left spec reviews: %+v", reviews)
			}
			reviews := apitest.ListReviews(t, f.Rig.Handler, verification.Artifact.ID)
			if previousReview == "" && len(reviews) != 0 || previousReview != "" && (len(reviews) != 1 || reviews[0].ID != previousReview) {
				t.Errorf("refusal changed Verification reviews: %+v (previous review %q)", reviews, previousReview)
			}
			artifactID, version := verification.Artifact.ID, verification.Version.Number
			blockID := "own-check"
			if name == "no approved serves link" {
				artifactID, version = child.PrimaryArtifactID, 1
				blockID = "read-title"
			} else if strings.Contains(name, "parent-carried") {
				blockID = "carried"
			}
			f.RequireNoAsk(t, child.Key)
			if body := response.Body.String(); !strings.Contains(body, artifactID) ||
				!strings.Contains(body, fmt.Sprintf("v%d", version)) || !strings.Contains(body, blockID) ||
				!strings.Contains(body, "A person must approve") {
				t.Fatalf("refusal did not name the document, exact version, and block %s: %s", blockID, body)
			}
		})
	}
}

func TestParentApprovalRefusalLeavesTheExistingSpecRequestAlone(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	specAsk := apitest.RequestApproval(t, f.Rig.Handler, child.PrimaryArtifactID)
	original := f.Verification(t, child.Key, f.Check("own-check", apitest.ParentApprovalReadCheck))
	apitest.ReviewDocument(t, f.Rig.Handler, original.Artifact.ID, "alice", "approved", "")
	draft := f.Verification(t, child.Key, f.Check("own-check", parentApprovalDraftCheck))
	if draft.Version.Number != 2 || draft.Artifact.ID != original.Artifact.ID {
		t.Fatalf("Verification draft = %+v, want v2 of %s", draft, original.Artifact.ID)
	}

	input := map[string]any{
		"spec_version": 1, "verification_version": 2,
		"divides": map[string]string{"read-title": f.ParentRequirementRef()},
	}
	before := len(apitest.IssueEvents(t, f.Rig.Handler, child.Key))
	for range 2 {
		apitest.RequireTaken(t, "report weaker Verification after a spec-only request",
			f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), http.StatusConflict)
	}
	if after := len(apitest.IssueEvents(t, f.Rig.Handler, child.Key)); after != before {
		t.Fatalf("refused parent approval changed the child's event count from %d to %d", before, after)
	}
	path := "/api/v1/issues/" + child.Key + "/asks?state=open"
	read := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, "alice")
	apitest.RequireTaken(t, "read pending design requests", read, http.StatusOK)
	asks := apitest.DecodeBody[[]model.Ask](t, read)
	if len(asks) != 1 || asks[0].ID != specAsk.ID ||
		asks[0].Approval == nil || len(asks[0].Approval.Documents) != 1 {
		t.Fatalf("open requests = %+v, want only the original spec request", asks)
	}
	doc := asks[0].Approval.Documents[0]
	if doc.ArtifactID != child.PrimaryArtifactID || doc.Version != 1 || doc.RequestedVersion != 1 {
		t.Fatalf("existing spec request changed: %+v", doc)
	}
}

func TestParentApprovalLeavesBothPersonsApprovalRequestsOpen(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	apitest.AssignIssue(t, f.Rig.Handler, child.Key, "bob")
	verification := f.Verification(t, child.Key, f.Check("new-check", "The read gives the entry's title."))
	specAsk := apitest.RequestApproval(t, f.Rig.Handler, child.PrimaryArtifactID)
	checkAsk := apitest.RequestApproval(t, f.Rig.Handler, verification.Artifact.ID)
	inbox := &testserver.OwnDismissFixture{Handler: f.Rig.Handler, Database: f.Rig.Database}
	for _, id := range []string{specAsk.ID, checkAsk.ID} {
		inbox.SeedAskWithReaderThread(t, child.Key, id)
	}

	response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
		"spec_version": 1, "verification_version": 1,
		"divides": map[string]string{"read-title": f.ParentRequirementRef()},
	})
	apitest.RequireTaken(t, "record reviews without resolving either person's request", response, http.StatusCreated)
	recorded := apitest.DecodeBody[issues.ParentApprovalResponseForTest](t, response).Reviews
	if len(recorded) != 2 || recorded[0].ArtifactID != child.PrimaryArtifactID ||
		recorded[1].ArtifactID != verification.Artifact.ID {
		t.Fatalf("response reviews = %+v, want one review of each submitted document", recorded)
	}
	path := "/api/v1/issues/" + child.Key + "/asks?state=open"
	read := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, "alice")
	apitest.RequireTaken(t, "read open requests after parent approval", read, http.StatusOK)
	asks := apitest.DecodeBody[[]model.Ask](t, read)
	if len(asks) != 2 {
		t.Fatalf("open requests = %+v, want both %s and %s still open", asks, specAsk.ID, checkAsk.ID)
	}
	want := map[string]bool{specAsk.ID: true, checkAsk.ID: true}
	for _, ask := range asks {
		if !want[ask.ID] || ask.Answer != nil || ask.Resolution != nil {
			t.Fatalf("parent approval changed the person's request: %+v", ask)
		}
		delete(want, ask.ID)
		testserver.RequireNoOwnDismissal(t, inbox, apitest.OwnWrite{Person: "alice", RootID: ask.ID})
		testserver.RequireNoOwnDismissal(t, inbox, apitest.OwnWrite{Person: "bob", RootID: ask.ID})
	}
}

func TestAParentCannotBypassAWithdrawnPersonApproval(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	apitest.ReviewDocument(t, f.Rig.Handler, child.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviewDocument(t, f.Rig.Handler, child.PrimaryArtifactID, "alice", "changes_requested", "Reading the title is outside the agreed scope.")
	spec := fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n\nThe title is read once.\n", f.ParentRequirementRef())
	next := apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+child.Key, "spec.md", spec)
	if next.Artifact.ID != child.PrimaryArtifactID || next.Version.Number != 2 {
		t.Fatalf("child spec upload = %s v%d, want %s v2", next.Artifact.ID, next.Version.Number, child.PrimaryArtifactID)
	}
	apitest.RequireTaken(t, "a prose edit cannot bypass a person's withdrawal of approval",
		f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{"spec_version": 2}), http.StatusConflict)
	f.RequireNoAsk(t, child.Key)
}

func TestAnUnlinkedNewRequirementNeedsAPerson(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	apitest.RequireTaken(t, "a new requirement with no divides link",
		f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{"spec_version": 1}), http.StatusConflict)
	f.RequireNoAsk(t, child.Key)
}

func TestParentApprovalFormRefusalTellsTheArchitectWhatToFix(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixtureOn(t, testserver.TestServerOptions{SpecRoots: apitest.BrokerTestProject + "-1"})
	child := f.Child(t, f.ParentRequirementRef())
	doc := f.Verification(t, child.Key, f.Check("check", "The check passes when pull request #12 merges."))
	response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{"verification_version": doc.Version.Number})
	apitest.RequireTaken(t, "refuse a check that breaks the form", response, http.StatusConflict)
	form := apitest.DecodeBody[core.SpecFormErrorForTest](t, response)
	if form.Code != "SPEC_FORM" || len(form.Findings) == 0 || form.ChangesReason != "" ||
		strings.Contains(form.NextStep, "Request changes") || !strings.Contains(form.NextStep, "fix") && !strings.Contains(form.NextStep, "Fix") {
		t.Fatalf("the form refusal did not tell the architect to fix the text: %+v", form)
	}
	fixed := f.Verification(t, child.Key, f.Check("check", "The read returns a response."))
	apitest.RequireTaken(t, "approve the check after it fits the form",
		f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken,
			map[string]any{"verification_version": fixed.Version.Number}), http.StatusCreated)
	f.RequireReview(t, fixed.Artifact.ID, fixed.Version.Number)
}
