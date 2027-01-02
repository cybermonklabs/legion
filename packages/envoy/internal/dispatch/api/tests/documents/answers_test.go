//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type listedObject = map[string]json.RawMessage

type listedPage struct {
	Items []listedObject `json:"items"`
	Total int            `json:"total"`
	Next  *string        `json:"next"`
}

// composed mounts a test's server with the operations of the modules, which the server of package api alone has not.
var composed = testserver.TestServerOptions{Register: apptest.RegisterModules}

func answersServer(t *testing.T) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	return testserver.NewTestServer(t, composed)
}

func answersAddress(artifactID string) string {
	return "/api/v2/answers?sort=-event_seq&artifact=" + artifactID
}

func readListedPage(t *testing.T, handler http.Handler, target, login string) listedPage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body)
	}
	return apitest.DecodeBody[listedPage](t, response)
}

// answersAbout lists the answers about an artifact, the one that was recorded last first.
func answersAbout(t *testing.T, handler http.Handler, artifactID string) []listedObject {
	t.Helper()
	return readListedPage(t, handler, answersAddress(artifactID)+"&limit=200", "alice").Items
}

func textOf(t *testing.T, object listedObject, field string) string {
	t.Helper()
	raw, present := object[field]
	if !present {
		t.Fatalf("%v has no %s", object, field)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatalf("%s is %s, want a string: %v", field, raw, err)
	}
	return text
}

func timeOf(t *testing.T, answer listedObject) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, textOf(t, answer, "created_at"))
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func artifactsOf(t *testing.T, answer listedObject) []listedObject {
	t.Helper()
	var artifacts []listedObject
	if err := json.Unmarshal(answer["artifacts"], &artifacts); err != nil || artifacts == nil {
		t.Fatalf("artifacts is %s, want a list: %v", answer["artifacts"], err)
	}
	return artifacts
}

func artifactNamed(t *testing.T, answer listedObject, artifactID string) listedObject {
	t.Helper()
	var named []listedObject
	for _, artifact := range artifactsOf(t, answer) {
		if textOf(t, artifact, "id") == artifactID {
			named = append(named, artifact)
		}
	}
	if len(named) != 1 {
		t.Fatalf("answer %s names the artifact %s %d times, want once: %s", answer["id"], artifactID, len(named), answer["artifacts"])
	}
	return named[0]
}

func reviewIn(t *testing.T, answer listedObject, artifactID string) listedObject {
	t.Helper()
	artifact := artifactNamed(t, answer, artifactID)
	review := listedObject{}
	for _, place := range []struct {
		object         listedObject
		review, answer string
	}{
		{artifact, "id", "review_id"}, {artifact, "artifact_id", "id"}, {artifact, "version", "version"},
		{artifact, "carries_version", "carries_version"}, {artifact, "reason", "reason"}, {artifact, "reason_tree", "reason_tree"},
		{artifact, "content_sha256", "content_sha256"}, {artifact, "content_sha256_source", "content_sha256_source"},
		{answer, "state", "outcome"}, {answer, "kind", "kind"}, {answer, "actor", "actor"}, {answer, "ask_id", "ask_id"},
		{answer, "created_at", "created_at"}, {answer, "parent_issue_key", "parent_issue_key"},
	} {
		if value, present := place.object[place.answer]; present {
			review[place.review] = value
		}
	}
	return review
}

func requireAnswersAreReviews(t *testing.T, handler http.Handler, artifactID string, want ...string) {
	t.Helper()
	var listed []string
	for _, limit := range []int{1, 2, 3, 200} {
		page := fmt.Sprintf("limit=%d", limit)
		reviews := readListedPage(t, handler, "/api/v2/artifacts/"+artifactID+"/reviews?"+page, "alice")
		answers := readListedPage(t, handler, answersAddress(artifactID)+"&"+page, "alice")
		if answers.Total != reviews.Total || len(answers.Items) != len(reviews.Items) {
			t.Fatalf("%s: answers hold %d of %d, and the reviews %d of %d", page, len(answers.Items), answers.Total, len(reviews.Items), reviews.Total)
		}
		ids := map[string]bool{}
		for index, review := range reviews.Items {
			if got := reviewIn(t, answers.Items[index], artifactID); !reflect.DeepEqual(got, review) {
				t.Errorf("%s: answer %d tells the review as\n%s\nand the list of reviews as\n%s", page, index, encoded(t, got), encoded(t, review))
			}
			ids[textOf(t, answers.Items[index], "id")] = true
			if limit == 200 {
				listed = append(listed, reviewWords(t, review))
			}
		}
		if len(ids) != len(answers.Items) {
			t.Errorf("%s: %d answers have %d ids, want one each", page, len(answers.Items), len(ids))
		}
	}
	if !slices.Equal(listed, want) {
		t.Errorf("the reviews are\n%s\nwant\n%s", strings.Join(listed, "\n"), strings.Join(want, "\n"))
	}
}

func encoded(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func reviewWords(t *testing.T, review listedObject) string {
	t.Helper()
	words := textOf(t, review, "kind") + " " + textOf(t, review, "state") + " v" + string(review["version"])
	if carried := string(review["carries_version"]); carried != "null" {
		words += " carries v" + carried
	}
	if string(review["ask_id"]) != "null" {
		words += " through a request"
	}
	if parent, present := review["parent_issue_key"]; present {
		words += " of " + string(parent)
	}
	return words
}

type twoArtifactRequest struct {
	handler                       http.Handler
	issue, spec, verification, id string
	database                      *store.Store
}

func carriedWhileTheRequestStaysOpen(t *testing.T) twoArtifactRequest {
	t.Helper()
	handler, _, _ := answersServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "One of two is carried", "Context\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context", "Context, revised", 2)
	request := apitest.RequestApprovalWithVerification(t, handler, issue.PrimaryArtifactID)
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context, revised", "Context", 3)
	if still := testserver.ReadBlockAsk(t, handler, request.ID); still.State != "open" {
		t.Fatalf("the request is %s after the carry, want it open", still.State)
	}
	apitest.ReviewDocument(t, handler, verification, "alice", "approved", "")
	if answered := testserver.ReadBlockAsk(t, handler, request.ID); answered.State != "answered" {
		t.Fatalf("the request is %s after the approval, want it answered", answered.State)
	}
	return twoArtifactRequest{handler: handler, issue: issue.Key, spec: issue.PrimaryArtifactID, verification: verification, id: request.ID}
}

func carriedToCloseTheRequest(t *testing.T) twoArtifactRequest {
	t.Helper()
	handler, _, _ := answersServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The carry answers", "Context\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviewDocument(t, handler, verification, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, verification, "One.", "One, revised.", 2)
	request := apitest.RequestApprovalWithVerification(t, handler, issue.PrimaryArtifactID)
	apitest.ReviseDocument(t, handler, verification, "One, revised.", "One.", 3)
	if answered := testserver.ReadBlockAsk(t, handler, request.ID); answered.State != "answered" {
		t.Fatalf("the request is %s after the carry, want it answered", answered.State)
	}
	return twoArtifactRequest{handler: handler, issue: issue.Key, spec: issue.PrimaryArtifactID, verification: verification, id: request.ID}
}

func approvedInOneAct(t *testing.T) twoArtifactRequest {
	t.Helper()
	handler, database, _ := answersServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Two in one act", "Context\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID
	request := apitest.RequestApprovalWithVerification(t, handler, issue.PrimaryArtifactID)
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	return twoArtifactRequest{handler: handler, issue: issue.Key, spec: issue.PrimaryArtifactID, verification: verification, id: request.ID, database: database}
}

func TestTheAnswersAboutAnArtifactAreItsReviews(t *testing.T) {
	t.Parallel()
	t.Run("an approval that another replaced, a request for changes and an approval carried twice", func(t *testing.T) {
		t.Parallel()
		handler, _, _ := answersServer(t)
		spec := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed often", "A spec").PrimaryArtifactID
		apitest.ReviewDocument(t, handler, spec, "bob", "approved", "")
		apitest.ReviewDocument(t, handler, spec, "alice", "changes_requested", "Name the **rollback** path.")
		apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
		apitest.ReviseDocument(t, handler, spec, "A spec", "A revised spec", 2)
		apitest.ReviseDocument(t, handler, spec, "A revised spec", "A spec", 3)
		apitest.RequireReviewCarriedWith(t, handler, spec, 3, 1, apitest.RestoreSentence(1), nil)
		apitest.ReviseDocument(t, handler, spec, "A spec", "A spec again", 4)
		apitest.ReviseDocument(t, handler, spec, "A spec again", "A spec", 5)
		requireAnswersAreReviews(t, handler, spec,
			"person approved v5 carries v1", "person approved v3 carries v1", "person approved v1", "person changes_requested v1", "person approved v1")
	})
	t.Run("an approval carried under a request that stayed open until the person approved both", func(t *testing.T) {
		t.Parallel()
		world := carriedWhileTheRequestStaysOpen(t)
		requireAnswersAreReviews(t, world.handler, world.verification, "person approved v1 through a request")
		requireAnswersAreReviews(t, world.handler, world.spec, "person approved v3 through a request", "person approved v3 carries v1 through a request", "person approved v1")
	})
	t.Run("an approval carried to close its request", func(t *testing.T) {
		t.Parallel()
		world := carriedToCloseTheRequest(t)
		requireAnswersAreReviews(t, world.handler, world.verification, "person approved v3 carries v1 through a request", "person approved v1")
		requireAnswersAreReviews(t, world.handler, world.spec, "person approved v1")
	})
	t.Run("the review of a plan", func(t *testing.T) {
		t.Parallel()
		handler, _, _ := answersServer(t)
		issue := apitest.CreateInteractionIssue(t, handler, "PLAN", "A plan", "A spec\n")
		plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n").Artifact.ID
		recorded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": 1})
		if recorded.Code != http.StatusCreated {
			t.Fatalf("review the plan: %d %s", recorded.Code, recorded.Body)
		}
		requireAnswersAreReviews(t, handler, plan, "plan_review approved v1")
	})
	t.Run("a parent's approval of two artifacts", func(t *testing.T) {
		t.Parallel()
		f := testserver.NewParentApprovalFixtureOn(t, composed)
		child, verification := f.ChildWithParentApprovals(t)
		of := fmt.Sprintf(" of %q", f.Parent.Key)
		requireAnswersAreReviews(t, f.Rig.Handler, child.PrimaryArtifactID, "parent_owner approved v1"+of)
		requireAnswersAreReviews(t, f.Rig.Handler, verification.Artifact.ID, "parent_owner approved v2"+of)
	})
	for name, person := range overlappingReviewers {
		t.Run("a review that began first and was recorded last, by "+name, func(t *testing.T) {
			t.Parallel()
			handler, spec := reviewRecordedLate(t, person)
			requireAnswersAreReviews(t, handler, spec, "person changes_requested v1", "person approved v1")
			answers := answersAbout(t, handler, spec)
			if first, second := timeOf(t, answers[0]), timeOf(t, answers[1]); !first.Before(second) {
				t.Errorf("the newest answer is of %s and the one before it of %s, want the one that began first on top", first, second)
			}
		})
	}
}

var overlappingReviewers = map[string]string{"another person": "bob", "the same person": "alice"}

// reviewRecordedLate approves as alice while a transaction is open in which person then requests changes.
func reviewRecordedLate(t *testing.T, person string) (http.Handler, string) {
	t.Helper()
	handler, database, deps := answersServer(t)
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "Recorded late", "A spec").PrimaryArtifactID
	artifact := apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+spec, nil, "alice"))
	ctx := context.Background()
	late, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = late.Rollback(ctx) }()
	if _, err := late.Exec(ctx, "select now()"); err != nil {
		t.Fatal(err)
	}
	apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
	reason := "Name who runs the restore."
	if _, _, err := apitest.WriteReviewInTx(ctx, late, deps.Events, artifact, 1, "changes_requested", docs.ReviewKindPerson,
		model.Actor{Kind: "user", ID: person}, &reason, nil); err != nil {
		t.Fatal(err)
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return handler, spec
}

func TestOneActIsOneAnswerThatNamesEachOfItsArtifacts(t *testing.T) {
	t.Parallel()
	named := func(t *testing.T, answer listedObject) []string {
		t.Helper()
		var ids []string
		for _, artifact := range artifactsOf(t, answer) {
			ids = append(ids, textOf(t, artifact, "id"))
		}
		return ids
	}
	requireSame := func(t *testing.T, one, other listedObject) {
		t.Helper()
		if !reflect.DeepEqual(one, other) {
			t.Errorf("one act reads as\n%s\nand, asked about its other artifact, as\n%s", encoded(t, one), encoded(t, other))
		}
	}
	t.Run("a person's approval of two", func(t *testing.T) {
		t.Parallel()
		world := approvedInOneAct(t)
		spec, verification := answersAbout(t, world.handler, world.spec), answersAbout(t, world.handler, world.verification)
		if len(spec) != 1 || len(verification) != 1 {
			t.Fatalf("answers = %s and %s, want one of each artifact", encoded(t, spec), encoded(t, verification))
		}
		requireSame(t, spec[0], verification[0])
		if got := named(t, spec[0]); !slices.Contains(got, world.spec) || !slices.Contains(got, world.verification) || len(got) != 2 {
			t.Errorf("the approval names %v, want %s and %s", got, world.spec, world.verification)
		}
		if string(spec[0]["carried"]) != "false" || string(spec[0]["by_person"]) != "true" || encoded(t, spec[0]["selected"]) != `["Approve"]` {
			t.Errorf("the approval is %s, want the person's own, with what they chose", encoded(t, spec[0]))
		}
		var ask struct {
			ID, Kind, State string
			Current         bool
		}
		if err := json.Unmarshal(spec[0]["ask"], &ask); err != nil || ask.ID != world.id || ask.Kind != "approval" || ask.State != "answered" || !ask.Current {
			t.Errorf("its ask is %s, want the answered request %s: %v", spec[0]["ask"], world.id, err)
		}

	})
	t.Run("a carry beside the approval that closed the request", func(t *testing.T) {
		t.Parallel()
		world := carriedWhileTheRequestStaysOpen(t)
		spec, verification := answersAbout(t, world.handler, world.spec), answersAbout(t, world.handler, world.verification)
		carry := spec[slices.IndexFunc(spec, func(answer listedObject) bool { return string(answer["carried"]) == "true" })]
		if got := named(t, carry); !slices.Equal(got, []string{world.spec}) {
			t.Errorf("the carry names %v, want %s alone", got, world.spec)
		}
		if textOf(t, carry, "ask_id") != world.id || string(carry["text"]) != "null" || encoded(t, carry["selected"]) != "[]" {
			t.Errorf("the carry is %s, want it under the request %s with no words of an answer", encoded(t, carry), world.id)
		}
		if textOf(t, carry, "id") == textOf(t, verification[0], "id") {
			t.Errorf("the carry and the approval have one id, %s", carry["id"])
		}
		if string(verification[0]["carried"]) != "false" || encoded(t, verification[0]["selected"]) != `["Approve"]` {
			t.Errorf("the approval is %s, want the person's own", encoded(t, verification[0]))
		}
	})
	t.Run("a carry that closed the request", func(t *testing.T) {
		t.Parallel()
		world := carriedToCloseTheRequest(t)
		carry := answersAbout(t, world.handler, world.verification)[0]
		if got := named(t, carry); !slices.Equal(got, []string{world.verification}) {
			t.Errorf("the carry names %v, want %s alone, whatever its request named", got, world.verification)
		}
		if string(carry["carried"]) != "true" || encoded(t, carry["selected"]) != `["Approve"]` {
			t.Errorf("the carry is %s, want it carried and the answer of its request", encoded(t, carry))
		}
	})
	t.Run("a parent's approval of two", func(t *testing.T) {
		t.Parallel()
		f := testserver.NewParentApprovalFixtureOn(t, composed)
		child, verification := f.ChildWithParentApprovals(t)
		one, other := answersAbout(t, f.Rig.Handler, child.PrimaryArtifactID), answersAbout(t, f.Rig.Handler, verification.Artifact.ID)
		requireSame(t, one[0], other[0])
		if got := named(t, one[0]); len(got) != 2 || string(one[0]["by_person"]) != "false" {
			t.Errorf("the parent's approval is %s, want it of two artifacts and of no person", encoded(t, one[0]))
		}
		if ask, present := one[0]["ask"]; present || string(one[0]["ask_id"]) != "null" {
			t.Errorf("the parent's approval has the ask %s, want none", ask)
		}
	})
}

func TestTwoReviewsOfOneArtifactInOneActAreTwoAnswers(t *testing.T) {
	t.Parallel()
	handler, database, deps := answersServer(t)
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed twice at once", "A spec").PrimaryArtifactID
	artifact := apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+spec, nil, "alice"))
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var written []string
	for range 2 {
		review, _, err := apitest.WriteReviewInTx(t.Context(), tx, deps.Events, artifact, 1, "approved", docs.ReviewKindPerson, model.Actor{Kind: "user", ID: "alice"}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		written = append(written, review.ID)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireAnswersAreReviews(t, handler, spec, "person approved v1", "person approved v1")
	for index, answer := range answersAbout(t, handler, spec) {
		want := written[1-index]
		if id, review := textOf(t, answer, "id"), textOf(t, artifactNamed(t, answer, spec), "review_id"); id != want || review != want {
			t.Errorf("answer %d has the id %s and the review %s, want %s for both", index, id, review, want)
		}
	}
}

func TestTheNewestAnswerAboutAnArtifactIsItsApproval(t *testing.T) {
	t.Parallel()
	requireApproval := func(t *testing.T, handler http.Handler, artifactID string) {
		t.Helper()
		document := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID, nil, "alice")
		approval := apitest.DecodeBody[struct{ Approval listedObject }](t, document).Approval
		answer := answersAbout(t, handler, artifactID)[0]
		artifact := artifactNamed(t, answer, artifactID)
		approvedAt, err := time.Parse(time.RFC3339Nano, textOf(t, approval, "at"))
		if err != nil || !timeOf(t, answer).Equal(approvedAt) {
			t.Errorf("the newest answer is of %s and the approval of %s, want one time: %v", answer["created_at"], approval["at"], err)
		}
		carries := approval["carries_version"]
		if carries == nil {
			carries = json.RawMessage("null")
		}
		for _, pair := range []struct {
			what          string
			answer, given json.RawMessage
		}{
			{"version", artifact["version"], approval["version"]}, {"outcome", answer["outcome"], approval["state"]},
			{"actor", answer["actor"], approval["by"]}, {"kind", answer["kind"], approval["kind"]}, {"carries_version", artifact["carries_version"], carries},
			{"event_seq", artifact["event_seq"], approval["seq"]},
		} {
			if string(pair.answer) != string(pair.given) {
				t.Errorf("the newest answer has the %s %s, and the document's approval %s", pair.what, pair.answer, pair.given)
			}
		}
		if string(artifact["stands"]) != "true" {
			t.Errorf("the newest answer stands is %s, want it true as the approval is", artifact["stands"])
		}
	}
	t.Run("an approval carried to a later version", func(t *testing.T) {
		t.Parallel()
		world := carriedWhileTheRequestStaysOpen(t)
		requireApproval(t, world.handler, world.spec)
		requireApproval(t, world.handler, world.verification)
	})
	for name, person := range overlappingReviewers {
		t.Run("a request for changes that began first and was recorded last, by "+name, func(t *testing.T) {
			t.Parallel()
			handler, spec := reviewRecordedLate(t, person)
			requireApproval(t, handler, spec)
		})
	}
	t.Run("a parent's approval", func(t *testing.T) {
		t.Parallel()
		f := testserver.NewParentApprovalFixtureOn(t, composed)
		child, verification := f.ChildWithParentApprovals(t)
		requireApproval(t, f.Rig.Handler, child.PrimaryArtifactID)
		requireApproval(t, f.Rig.Handler, verification.Artifact.ID)
	})
}

func TestAReviewShowsTheNumberOfItsEvent(t *testing.T) {
	t.Parallel()
	requireNumbers := func(t *testing.T, handler http.Handler, artifactID string, want []string) {
		t.Helper()
		var shown []string
		for _, answer := range answersAbout(t, handler, artifactID) {
			shown = append(shown, string(artifactNamed(t, answer, artifactID)["event_seq"]))
		}
		if !slices.Equal(shown, want) {
			t.Errorf("the answers about %s show the numbers %q, want %q", artifactID, shown, want)
		}
	}
	t.Run("the log of the issue", func(t *testing.T) {
		t.Parallel()
		world := carriedWhileTheRequestStaysOpen(t)
		recorded := map[string][]string{}
		for _, event := range readListedPage(t, world.handler, "/api/v2/issues/"+world.issue+"/events?limit=200", "alice").Items {
			if kind := textOf(t, event, "type"); kind != "artifact.approved" && kind != "artifact.changes_requested" {
				continue
			}
			var payload listedObject
			if err := json.Unmarshal(event["payload"], &payload); err != nil {
				t.Fatal(err)
			}
			of := textOf(t, payload, "artifact_id")
			recorded[of] = append([]string{string(event["seq"])}, recorded[of]...)
		}
		for artifactID, reviews := range map[string]int{world.spec: 3, world.verification: 1} {
			if len(recorded[artifactID]) != reviews {
				t.Fatalf("the log holds the reviews %q of %s, want %d", recorded[artifactID], artifactID, reviews)
			}
			requireNumbers(t, world.handler, artifactID, recorded[artifactID])
		}
	})
	t.Run("a review that is older than the numbers", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := answersServer(t)
		spec := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed before the numbers", "A spec").PrimaryArtifactID
		apitest.ReviewDocument(t, handler, spec, "bob", "approved", "")
		makeFirstRecorded(t, database, spec)
		requireNumbers(t, handler, spec, []string{"null"})
	})
}

func TestAnAnswerWithoutAReviewIsNotAboutTheArtifact(t *testing.T) {
	t.Parallel()
	handler, _, _ := answersServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Questions on the spec", "A spec")
	for _, question := range []string{"Which region goes first?", "Which region goes last?"} {
		asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}, "actor": apitest.SessionActor(),
			"anchor": map[string]any{"artifact": "spec", "quote": "A spec"},
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("ask on the spec: %d %s", asked.Code, asked.Body)
		}
		id := apitest.DecodeBody[model.Ask](t, asked).ID
		if question == "Which region goes first?" {
			apitest.AnswerAskV2(t, handler, id, "alice", map[string]any{"selected": []string{"Yes"}})
		} else {
			apitest.DeclineAskV2(t, handler, id, "alice")
		}
	}
	if answers := answersAbout(t, handler, issue.PrimaryArtifactID); len(answers) != 0 {
		t.Errorf("the answers about the spec are %s, want none: no review was recorded", encoded(t, answers))
	}
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	requireAnswersAreReviews(t, handler, issue.PrimaryArtifactID, "person approved v1")
}

func TestAnAnswerKeepsItsIdAndLeavesOutAnArtifactThatIsDeleted(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixtureOn(t, composed)
	child, verification := f.ChildWithParentApprovals(t)
	makeFirstRecorded(t, f.Rig.Database, verification.Artifact.ID)
	before := answersAbout(t, f.Rig.Handler, child.PrimaryArtifactID)[0]
	recordedFirst := textOf(t, artifactNamed(t, before, verification.Artifact.ID), "review_id")
	if id := textOf(t, before, "id"); id != recordedFirst {
		t.Fatalf("the answer's id is %s, want the review that was recorded first, %s", id, recordedFirst)
	}
	apitest.MarkDeleted(t, f.Rig.Database, verification.Artifact.ID, 1)

	after := answersAbout(t, f.Rig.Handler, child.PrimaryArtifactID)[0]
	if id := textOf(t, after, "id"); id != recordedFirst {
		t.Errorf("the answer's id is %s once an artifact of it is deleted, want %s as before", id, recordedFirst)
	}
	if artifacts := artifactsOf(t, after); len(artifacts) != 1 || textOf(t, artifacts[0], "id") != child.PrimaryArtifactID {
		t.Errorf("the answer names %s, want the spec alone", after["artifacts"])
	}
	deleted := answersAbout(t, f.Rig.Handler, verification.Artifact.ID)
	if len(deleted) != 1 || textOf(t, deleted[0], "id") != recordedFirst {
		t.Fatalf("the answers about the deleted artifact are %s, want the one that its reviews list", encoded(t, deleted))
	}
	artifactNamed(t, deleted[0], verification.Artifact.ID)
}

func makeFirstRecorded(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	changed, err := database.Pool.Exec(t.Context(), `update artifact_reviews set event_seq = null where artifact_id = $1`, artifactID)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("take the sequence from %d reviews, want one: %v", changed.RowsAffected(), err)
	}
}

func TestAnAnswerSaysWhetherItStandsForEachArtifact(t *testing.T) {
	t.Parallel()
	handler, _, _ := answersServer(t)
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "What stands", "A spec").PrimaryArtifactID
	stands := func(want ...bool) {
		t.Helper()
		var got []bool
		for _, answer := range answersAbout(t, handler, spec) {
			got = append(got, string(artifactNamed(t, answer, spec)["stands"]) == "true")
		}
		if !slices.Equal(got, want) {
			t.Errorf("the answers stand as %v, newest first, want %v", got, want)
		}
	}
	apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
	stands(true)
	apitest.ReviseDocument(t, handler, spec, "A spec", "A revised spec", 2)
	stands(false)
	apitest.ReviewDocument(t, handler, spec, "bob", "changes_requested", "Name the rollback path.")
	stands(true, false)
	apitest.ReviseDocument(t, handler, spec, "A revised spec", "A third spec", 3)
	stands(true, false)
	apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
	stands(true, false, false)
}

func TestTheAnswersAboutAHiddenArtifactAreThoseOfOneThatIsMissing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, composed)
	apitest.ReviewDocument(t, rig.Handler, rig.Private.Document, apitest.ListedPerson, "approved", "")
	read := func(artifactID, login string) (int, string) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, answersAddress(artifactID), nil, login)
		return response.Code, strings.ReplaceAll(response.Body.String(), artifactID, "the artifact")
	}
	status, hidden := read(rig.Private.Document, apitest.UnlistedPerson)
	if missingStatus, missing := read(apitest.MissingDocument, apitest.UnlistedPerson); status != missingStatus || hidden != missing {
		t.Errorf("a hidden artifact answers %d %s, and a missing one %d %s", status, hidden, missingStatus, missing)
	}
	if status != http.StatusNotFound || !strings.Contains(hidden, apicode.ArtifactNotFound.Name()) {
		t.Errorf("a hidden artifact answers %d %s, want 404 %s", status, hidden, apicode.ArtifactNotFound.Name())
	}
	if seen := readListedPage(t, rig.Handler, answersAddress(rig.Private.Document), apitest.ListedPerson); len(seen.Items) != 1 || seen.Total != 1 {
		t.Errorf("a member of the project reads %s, want the one review", encoded(t, seen.Items))
	}
	if none := readListedPage(t, rig.Handler, answersAddress(rig.Public.Document), apitest.UnlistedPerson); none.Items == nil || len(none.Items) != 0 {
		t.Errorf("an artifact without a review reads %s, want an empty list", encoded(t, none.Items))
	}
}

func TestAnArtifactThatTheCallerCanNoLongerReadIsNotFound(t *testing.T) {
	t.Parallel()
	handler, database, deps := answersServer(t)
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "Read before and after", "A spec").PrimaryArtifactID
	apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
	apitest.ReviewDocument(t, handler, spec, "alice", "changes_requested", "Name the limit.")
	first := readListedPage(t, handler, answersAddress(spec)+"&limit=1", "bob")
	if len(first.Items) != 1 || first.Total != 2 || first.Next == nil {
		t.Fatalf("the first page holds %d of %d with the next %v, want one of two and a next", len(first.Items), first.Total, first.Next)
	}
	testserver.MakeProjectPrivate(t, database, deps, "TEST")
	for _, address := range []string{answersAddress(spec), *first.Next} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, "bob")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != apicode.ArtifactNotFound.Name() {
			t.Errorf("GET %s: %d %s, want 404 %s", address, response.Code, response.Body, apicode.ArtifactNotFound.Name())
		}
	}
	if owner := readListedPage(t, handler, answersAddress(spec), "alice"); len(owner.Items) != 2 || owner.Total != 2 {
		t.Errorf("the owner reads %d of %d answers, want both", len(owner.Items), owner.Total)
	}
}

func TestAnArtifactThatNobodyHasIsNotFound(t *testing.T) {
	t.Parallel()
	handler, _, _ := answersServer(t)
	for _, artifact := range []string{apitest.MissingDocument, "not-an-id", "1111"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, answersAddress(artifact), nil, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != apicode.ArtifactNotFound.Name() {
			t.Errorf("artifact=%s: %d %s, want 404 %s", artifact, response.Code, response.Body, apicode.ArtifactNotFound.Name())
		}
	}
}

func TestABadQueryOfTheAnswersIsRefused(t *testing.T) {
	t.Parallel()
	handler, _, _ := answersServer(t)
	artifact := "artifact=" + apitest.CreateInteractionIssue(t, handler, "TEST", "Refusals", "A spec").PrimaryArtifactID
	sort := "sort=-event_seq"
	both := artifact + "&" + sort
	for _, refused := range []struct{ query, code, input string }{
		{sort, "INVALID_INPUT", "artifact"}, {"artifact=&" + sort, "INVALID_INPUT", "artifact"}, {"artifact&" + sort, "INVALID_INPUT", "artifact"},
		{"artifact=%00&" + sort, "INVALID_INPUT", "artifact"}, {both + "&" + artifact, "INVALID_INPUT", "artifact"},
		{artifact, "INVALID_INPUT", "sort"}, {artifact + "&sort=", "INVALID_INPUT", "sort"}, {artifact + "&sort=+event_seq", "INVALID_INPUT", "sort"}, {artifact + "&sort=-created_at", "INVALID_INPUT", "sort"},
		{both + "&" + sort, "INVALID_INPUT", "sort"},
		{both + "&limit=201", "INVALID_INPUT", "limit"}, {both + "&limit=-1", "INVALID_INPUT", "limit"}, {both + "&limit=abc", "INVALID_INPUT", "limit"}, {both + "&limit=", "INVALID_INPUT", "limit"},
		{both + "&page_token=", "INVALID_INPUT", "page_token"},
		{both + "&offset=1", "QUERY_KEY_UNKNOWN", ""}, {both + "&ask=" + apitest.MissingDocument, "INVALID_INPUT", "artifact"},
		{"ask=" + apitest.MissingDocument + "&" + sort, "INVALID_INPUT", "sort"}, {"ask=" + apitest.MissingDocument + "&sort=event_seq", "INVALID_INPUT", "sort"},
		{"ask=" + apitest.MissingDocument + "&sort=id", "INVALID_INPUT", "sort"}, {"", "INVALID_INPUT", "artifact"},
	} {
		t.Run(refused.query, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/answers?"+refused.query, nil, "alice")
			var body struct{ Code, Detail string }
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusBadRequest || body.Code != refused.code || !strings.Contains(body.Detail, refused.input) {
				t.Errorf("%d %s, want 400 %s of %q: %v", response.Code, response.Body, refused.code, refused.input, err)
			}
		})
	}
}

func TestTheAnswersTakeTheKeySessionBesideTheirOwn(t *testing.T) {
	t.Parallel()
	handler, _, _ := answersServer(t)
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "Read for a session", "A spec").PrimaryArtifactID
	if page := readListedPage(t, handler, answersAddress(spec)+"&session=x", "alice"); page.Items == nil || page.Total != 0 {
		t.Errorf("the list holds %s of %d, want an empty list", encoded(t, page.Items), page.Total)
	}
}

// TestTheAnswersAboutAnArtifactAreTheSameInEachStateOfRowSecurity reads the reviews of an artifact in a public and in a
// private project beside a request pool. At the end the reviews are hidden from the role of requests, and the list is
// empty: the statement ran in that role.
func TestTheAnswersAboutAnArtifactAreTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const outsider, listed = "erin@example.com", "carol@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	artifacts := map[string]string{}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		issue := rig.Issue(t, project, "Reviewed in "+project, map[string]any{"spec": "A spec"})
		artifacts[project] = rig.CascadeIssue(t, issue).PrimaryArtifactID
		apitest.ReviewDocument(t, rig.Handler, artifacts[project], apitest.BrokerTestPerson, "approved", "")
	}
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", apitest.PrivateTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := map[string][2]bool{apitest.BrokerTestPerson: {true, true}, outsider: {true, false}}
		if state.Policies {
			callers[listed] = [2]bool{false, true}
		}
		state.RequireRole(t, "the answers", func() {
			for login, sees := range callers {
				for index, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
					answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, answersAddress(artifacts[project]), nil, login)
					if !sees[index] {
						apitest.RequireRefused(t, answer, http.StatusNotFound, apicode.ArtifactNotFound.Name())
						continue
					}
					if page := apitest.DecodeBody[listedPage](t, answer); answer.Code != http.StatusOK || len(page.Items) != 1 || page.Total != 1 {
						t.Errorf("while %s, %s at %s: %d %s, want the one review", state.Name, login, project, answer.Code, answer.Body)
					}
				}
			}
		})
	})

	public := artifacts[apitest.BrokerTestProject]
	storetest.HideFromRequests(t, rig.Database, "artifact_reviews", `artifact_id = '`+public+`'`)
	if page := readListedPage(t, rig.Handler, answersAddress(public), apitest.BrokerTestPerson); len(page.Items) != 0 || page.Total != 0 {
		t.Errorf("with the reviews hidden from the role of requests the list holds %d of %d, want none", len(page.Items), page.Total)
	}
}

// The pages end at each place of the list in turn, and so also on both sides of a review that has no number.
func TestTheNextOfEachPageLeadsThroughEveryAnswerAboutAnArtifactOnce(t *testing.T) {
	t.Parallel()
	handler, database, deps := answersServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed in many orders", "A spec")
	spec := issue.PrimaryArtifactID
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
	apitest.RequestApprovalWithVerification(t, handler, spec)
	artifact := apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+spec, nil, "alice"))
	review := func(tx pgx.Tx, state string) string {
		t.Helper()
		reason := "Name the limit."
		written, _, err := apitest.WriteReviewInTx(t.Context(), tx, deps.Events, artifact, 1, state, docs.ReviewKindPerson, model.Actor{Kind: "user", ID: "alice"}, &reason, nil)
		if err != nil {
			t.Fatal(err)
		}
		return written.ID
	}
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(t.Context(), "select now()"); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	commit := func(tx pgx.Tx) {
		t.Helper()
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	one := begin()
	oldest := []string{review(one, "approved"), review(one, "approved")}
	slices.Sort(oldest)
	commit(one)
	one = begin()
	old := review(one, "changes_requested")
	commit(one)
	if changed, err := database.Pool.Exec(t.Context(), `update artifact_reviews set event_seq = null where artifact_id = $1`, spec); err != nil || changed.RowsAffected() != 3 {
		t.Fatalf("take the numbers from %d reviews, want three: %v", changed.RowsAffected(), err)
	}
	apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
	var ofTwoArtifacts string
	if err := database.Pool.QueryRow(t.Context(), `select min(id::text) filter (where artifact_id = $1) from artifact_reviews
		where created_at = (select max(created_at) from artifact_reviews) having count(distinct artifact_id) = 2 and count(*) = 2`, spec).Scan(&ofTwoArtifacts); err != nil {
		t.Fatalf("the last act is no approval of two artifacts: %v", err)
	}
	late, pair := begin(), begin()
	pairOfOneTime := []string{review(pair, "approved"), review(pair, "approved")}
	commit(pair)
	recordedLast := review(late, "changes_requested")
	commit(late)

	want := []string{recordedLast, pairOfOneTime[1], pairOfOneTime[0], ofTwoArtifacts, old, oldest[1], oldest[0]}
	oldestFirst := slices.Clone(want)
	slices.Reverse(oldestFirst)
	for sort, want := range map[string][]string{"-event_seq": want, "event_seq": oldestFirst} {
		for limit := 1; limit <= len(want)+1; limit++ {
			var walked []string
			next := fmt.Sprintf("/api/v2/answers?sort=%s&artifact=%s&limit=%d", sort, spec, limit)
			for pages := 0; next != ""; pages++ {
				page := readListedPage(t, handler, next, "alice")
				if pages == len(want) || page.Total != len(want) || len(page.Items) > limit {
					t.Fatalf("sort=%s limit=%d: page %d holds %d of %d, want at most the limit, of %d", sort, limit, pages+1, len(page.Items), page.Total, len(want))
				}
				for _, answer := range page.Items {
					walked = append(walked, textOf(t, artifactNamed(t, answer, spec), "review_id"))
				}
				if left := len(want) - len(walked); (page.Next == nil) != (left == 0) {
					t.Fatalf("sort=%s limit=%d: the next of page %d is %v with %d answers left", sort, limit, pages+1, page.Next, left)
				}
				if next = ""; page.Next != nil {
					next = *page.Next
				}
			}
			if !slices.Equal(walked, want) {
				t.Errorf("sort=%s limit=%d: the pages hold %v, want %v", sort, limit, walked, want)
			}
		}
	}
	if none := readListedPage(t, handler, answersAddress(spec)+"&limit=0", "alice"); len(none.Items) != 0 || none.Total != len(want) || none.Next != nil {
		t.Errorf("limit=0 gives %d answers of %d with the next %v, want none of %d and no next", len(none.Items), none.Total, none.Next, len(want))
	}

	other := apitest.CreateInteractionIssue(t, handler, "OTHER", "Another", "A spec").PrimaryArtifactID
	first := readListedPage(t, handler, answersAddress(spec)+"&limit=2", "alice")
	for address, code := range map[string]apicode.Code{
		strings.ReplaceAll(*first.Next, spec, other):             apicode.PageTokenFilters,
		strings.Replace(*first.Next, "sort=-", "sort=", 1):       apicode.PageTokenFilters,
		answersAddress(spec) + "&limit=2&page_token=not-a-token": apicode.PageTokenInvalid,
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, "alice")
		if given, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || given != code.Name() {
			t.Errorf("GET %s: %d %s, want 400 %s", address, response.Code, response.Body, code.Name())
		}
	}
}

func TestTheAnswersAboutAnArtifactDoNotReadTheOtherArtifactsOfItsIssue(t *testing.T) {
	t.Parallel()
	const otherArtifacts = 3000
	credential, err := access.CredentialArgument(model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: model.Scopes}})
	if err != nil {
		t.Fatal(err)
	}
	for name, given := range map[string]func(t *testing.T) (http.Handler, *store.Store, string){
		"a person's approval of two": func(t *testing.T) (http.Handler, *store.Store, string) {
			world := approvedInOneAct(t)
			return world.handler, world.database, world.spec
		},
		"a parent's approval of two": func(t *testing.T) (http.Handler, *store.Store, string) {
			f := testserver.NewParentApprovalFixtureOn(t, composed)
			child, _ := f.ChildWithParentApprovals(t)
			return f.Rig.Handler, f.Rig.Database, child.PrimaryArtifactID
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, database, artifact := given(t)
			before := answersAbout(t, handler, artifact)
			if len(before) != 1 || len(artifactsOf(t, before[0])) != 2 {
				t.Fatalf("the answers are %s, want one act of two artifacts", encoded(t, before))
			}
			apitest.SeedExec(t, database, "the other artifacts of the issue", `
				insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
				select issue_key, project_key, 'other-' || n, 'other-' || n || '.txt', 'file', created_by
				from artifacts cross join generate_series(1, $2::int) n where id = $1`, artifact, otherArtifacts)
			if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "analyze artifacts"); err != nil {
				t.Fatal(err)
			}
			if after := answersAbout(t, handler, artifact); !reflect.DeepEqual(after, before) {
				t.Errorf("the answers are\n%s\nbeside %d other artifacts, and were\n%s", encoded(t, after), otherArtifacts, encoded(t, before))
			}
			statement := explaintest.Statement{SQL: documents.NewestArtifactAnswersStatementForTest, Args: []any{artifact, 51, string(credential)}}
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainBuffered(t, t.Context(), database.Pool, statement, mode, "json")
				read := 0.0
				for _, scan := range explaintest.ScanReads(t, plan) {
					if scan.Relation == "artifacts" {
						read += scan.RowsRead
					}
				}
				if read == 0 || read > 20 {
					t.Errorf("under %s the statement reads %.0f rows of artifacts, want those of the act alone:\n%s", mode, read, plan)
				}
			}
		})
	}
}

func TestATransactionRecordsSeveralReviewsOnlyForArtifactsThatItsRequestNames(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed together", "A spec")
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "# Notes\n").Artifact.ID
	reason := "Name the limit."
	record := func(t *testing.T, request *model.AskApproval, artifacts ...string) error {
		t.Helper()
		ctx := t.Context()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwners(ctx, tx, store.IssueOwner(issue.Key)); err != nil {
			t.Fatal(err)
		}
		ctx, ledger := api.ServerDepsForTest(served).Docs.Join(ctx, tx)
		defer ledger.Discard()
		for _, id := range artifacts {
			artifact, err := core.ArtifactMetadataForTest(ctx, tx, id)
			if err != nil {
				t.Fatal(err)
			}
			document := model.AskApprovalDocument{ArtifactID: id, Name: artifact.Name, Version: 1}
			if _, _, err := api.ServerQueueApprovalReviewsForTest(served, ctx, tx, ledger, artifact, request, document, "changes_requested",
				model.Actor{Kind: "user", ID: "alice"}, &reason, nil); err != nil {
				return err
			}
		}
		return ledger.Commit(ctx)
	}
	if err := record(t, nil, notes); err != nil {
		t.Fatalf("one review outside a request: %v", err)
	}
	for name, err := range map[string]error{
		"two reviews outside a request":                     record(t, nil, issue.PrimaryArtifactID, notes),
		"a review of an artifact its request does not name": record(t, &model.AskApproval{Documents: []model.AskApprovalDocument{{ArtifactID: issue.PrimaryArtifactID, Version: 1}}}, notes),
	} {
		if err == nil {
			t.Errorf("%s: recorded, want a refusal, since a read of the act would not find each of its reviews", name)
		}
	}
	if reviews := len(apitest.ListReviews(t, handler, issue.PrimaryArtifactID)) + len(apitest.ListReviews(t, handler, notes)); reviews != 1 {
		t.Errorf("%d reviews are recorded, want the one outside a request", reviews)
	}
}
