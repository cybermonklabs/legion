//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMyReviewsFilters(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "Review root", "A spec")
	child := apitest.CreateAnswerListIssue(t, handler, "Review child")
	other := apitest.CreateInteractionIssue(t, handler, "OTHER", "Other review", "A spec")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": root.Key}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("parent: %d %s", response.Code, response.Body)
	}
	standalone := testserver.CreateProjectDocument(t, handler, "OTHER", "Independent review", "# Review\n")
	token := apitest.MintPersonalToken(t, handler, "alice", "review-reader", []string{model.ScopePerson, model.ScopeApprove})
	var reviews []model.ArtifactReview
	for index, artifact := range []string{root.PrimaryArtifactID, child.PrimaryArtifactID, other.PrimaryArtifactID, standalone.ID} {
		body := map[string]any{"state": "changes_requested", "reason": "Keep the reason"}
		var response *httptest.ResponseRecorder
		if index == 1 {
			response = apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", body, token.Token)
		} else {
			response = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", body, "alice")
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("review: %d %s", response.Code, response.Body)
		}
		reviews = append(reviews, apitest.DecodeBody[model.ArtifactReview](t, response))
	}
	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+other.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request: %d %s", requested.Code, requested.Body)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+other.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("approve ask: %d %s", response.Code, response.Body)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+standalone.ID+"/reviews", map[string]any{"state": "approved"}, "bob"); response.Code != http.StatusCreated {
		t.Fatalf("bob review: %d %s", response.Code, response.Body)
	}
	require := func(query string, indices ...int) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, response.Code, response.Body)
		}
		var page struct {
			Rows []struct {
				model.ArtifactReview
				Document           struct{ ID, Name, Project, Slug string }
				Project, Root, Ref string
			}
			Total, Limit, Offset int
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Rows) != len(indices) || page.Total != len(indices) {
			t.Fatalf("%s: %s; want %d rows", query, response.Body, len(indices))
		}
		for index, want := range indices {
			row := page.Rows[index]
			if row.ID != reviews[want].ID || row.Document.ID != row.ArtifactID || row.Document.Name == "" || row.Document.Project == "" || row.Document.Slug == "" || row.State != "changes_requested" || row.Version != 1 || row.Actor.ID != "alice" || row.Ref == "" || row.CreatedAt.IsZero() {
				t.Fatalf("%s row = %+v want %s", query, row, reviews[want].ID)
			}
			if want == 1 && (row.Actor.Act == nil || row.Actor.Act.TokenName != "review-reader" || row.Root != root.Key || row.Project != "TEST") {
				t.Fatalf("review provenance/tree = %+v", row)
			}
		}
	}
	require("", 3, 2, 1, 0)
	require("?root="+root.Key, 1, 0)
	require("?root="+child.Key, 1)
	require("?through_token=no", 3, 2, 0)
	require("?since="+url.QueryEscape(reviews[2].CreatedAt.Format(time.RFC3339Nano)), 3, 2)
	require("?until="+url.QueryEscape(reviews[1].CreatedAt.Format(time.RFC3339Nano)), 1, 0)
	require("?since="+url.QueryEscape(reviews[2].CreatedAt.Add(time.Nanosecond).Format(time.RFC3339Nano)), 3)
	require("?until="+url.QueryEscape(reviews[1].CreatedAt.Add(-time.Nanosecond).Format(time.RFC3339Nano)), 0)
	require("?project=TEST&project=OTHER", 3, 2, 1, 0)
	require("?through_token=yes", 1)
	require("?through_token=review-reader", 1)
	require("?project=OTHER", 3, 2)
	require("?root="+child.Key+"&through_token=yes", 1)
	require("?project=TEST&root="+root.Key+"&through_token=review-reader&since="+url.QueryEscape(reviews[1].CreatedAt.Format(time.RFC3339Nano))+"&until="+url.QueryEscape(reviews[1].CreatedAt.Format(time.RFC3339Nano)), 1)
	for _, query := range []string{"?project=NONE", "?root=TEST-999999", "?through_token=absent", "?since=2099-01-01T00:00:00Z"} {
		require(query)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews?since=bad", nil, "alice"); response.Code != http.StatusBadRequest {
		t.Fatalf("bad time: %d %s", response.Code, response.Body)
	}
	if response := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/me/reviews", nil); response.Code != http.StatusForbidden {
		t.Fatalf("shared credential: %d %s", response.Code, response.Body)
	}
}

func TestMyReviewsUsesRequestCredential(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	const login = apitest.ListedPerson
	const publicReason = "Keep the public checklist current"
	const privateReason = "Revise the private checklist"
	const delegatedReason = "Approve the private child spec"
	publicReview := apitest.ReviewDocument(t, rig.Handler, rig.Public.Document, login, "changes_requested", publicReason)
	privateReview := apitest.ReviewDocument(t, rig.Handler, rig.Private.Document, login, "changes_requested", privateReason)
	child := apitest.AsOfIssue(t, rig.Handler, map[string]any{
		"project": rig.Private.Project, "title": "Private child for review", "spec": "The child spec.\n",
		"parent": rig.Private.Issue, "assignee": login,
	})
	var delegatedID string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		insert into artifact_reviews (artifact_id, version, state, kind, actor, reason, parent_issue_key, created_at)
		values ($1, 1, 'approved', 'parent_owner', '{"kind":"session","id":"architect","proven":true}', $2, $3,
		        (select max(created_at) from events) + interval '1 second')
		returning id::text`, child.PrimaryArtifactID, delegatedReason, rig.Private.Issue).Scan(&delegatedID); err != nil {
		t.Fatalf("seed the parent architect's review of the private child: %v", err)
	}
	token := apitest.MintPersonalToken(t, rig.Handler, login, "review-history", []string{model.ScopePerson}).Token
	const path = "/api/v1/me/reviews"
	type historyRow struct{ ID, Ref, Reason string }
	public := historyRow{publicReview.ID, rig.Public.Address() + "@v1", publicReason}
	private := historyRow{privateReview.ID, rig.Private.Address() + "@v1", privateReason}
	delegated := historyRow{delegatedID, "dispatch://" + child.Key + "/artifact/" + rig.Private.IssueSlug + "@v1", delegatedReason}
	require := func(what string, response *httptest.ResponseRecorder, total int, rows ...historyRow) {
		t.Helper()
		apitest.RequireTaken(t, what, response, http.StatusOK)
		page := apitest.DecodeBody[struct {
			Rows  []historyRow
			Total int
		}](t, response)
		if page.Total != total || !slices.Equal(page.Rows, rows) {
			t.Errorf("%s: total=%d rows=%+v, want total=%d rows=%+v", what, page.Total, page.Rows, total, rows)
		}
	}
	require("listed member at a browser", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login), 3, delegated, private, public)
	require("the same member's person-scoped token", apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token), 1, public)
	require("the token's first page", apitest.AgentRequest(t, rig.Handler, http.MethodGet, path+"?limit=1", nil, token), 1, public)
	require("the token filtering history by the private project", apitest.AgentRequest(t, rig.Handler, http.MethodGet, path+"?project="+rig.Private.Project, nil, token), 0)
}

func TestMyReviewsOrderMatchesAnswersAcrossOwners(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	busy := apitest.CreateInteractionIssue(t, handler, "TEST", "Owner with older activity", "A spec")
	quiet := apitest.CreateAnswerListIssue(t, handler, "Owner with newer review")
	for range 5 {
		written := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+busy.Key+"/comments", map[string]any{"body": "Older activity"}, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("activity: %d %s", written.Code, written.Body)
		}
	}
	review := func(artifact string) model.ArtifactReview {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", map[string]any{"state": "approved"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("review: %d %s", response.Code, response.Body)
		}
		return apitest.DecodeBody[model.ArtifactReview](t, response)
	}
	old, newer := review(busy.PrimaryArtifactID), review(quiet.PrimaryArtifactID)
	var oldSeq, newSeq, oldEvent, newEvent int64
	for _, entry := range []struct {
		review     model.ArtifactReview
		owner      string
		seq, event *int64
	}{
		{old, busy.Key, &oldSeq, &oldEvent}, {newer, quiet.Key, &newSeq, &newEvent},
	} {
		if err := database.Pool.QueryRow(t.Context(), `select r.event_seq, e.id
			from artifact_reviews r join events e on e.issue_key=$2 and e.seq=r.event_seq where r.id=$1`,
			entry.review.ID, entry.owner).Scan(entry.seq, entry.event); err != nil {
			t.Fatal(err)
		}
	}
	if oldSeq <= newSeq || oldEvent >= newEvent {
		t.Fatalf("fixture cannot detect owner-local ordering: old=(%d,%d) newer=(%d,%d)", oldSeq, oldEvent, newSeq, newEvent)
	}
	want := []string{newer.ID, old.ID}
	requireOrder := func() {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("history: %d %s", response.Code, response.Body)
		}
		page := apitest.DecodeBody[struct {
			Rows []model.ArtifactReview `json:"rows"`
		}](t, response)
		got := make([]string, len(page.Rows))
		for index, row := range page.Rows {
			got[index] = row.ID
		}
		if !slices.Equal(got, want) {
			t.Fatalf("review order=%v want newer owner first %v", got, want)
		}
	}
	requireOrder()
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for index, entry := range []struct {
		review, id string
		event      int64
	}{
		{old.ID, "ffffffff-ffff-4fff-8fff-fffffffffff0", oldEvent},
		{newer.ID, "00000000-0000-4000-8000-000000000010", newEvent},
	} {
		if _, err := database.Pool.Exec(t.Context(), `update artifact_reviews set id=$2, created_at=$3 where id=$1`, entry.review, entry.id, at); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `update events set created_at=$2 where id=$1`, entry.event, at); err != nil {
			t.Fatal(err)
		}
		want[1-index] = entry.id
	}
	requireOrder()
}

func TestMyReviewsFindsAPersonsReviewsByTheirIndexes(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementArgsRecorder{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: recorder})
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed", "A spec").PrimaryArtifactID
	apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
	if listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews", nil, "alice"); listed.Code != http.StatusOK {
		t.Fatalf("list alice's reviews: status=%d body=%s", listed.Code, listed.Body)
	}
	sent := recorder.Matching("from artifact_reviews review", "user_threads_login")
	if len(sent) != 1 {
		t.Fatalf("the route sent %d statements that find a person's reviews, want 1", len(sent))
	}
	var encoded []byte
	if err := storetest.Planned(t, database.Pool, storetest.IndexScan).
		QueryRow(t.Context(), "explain (format json) "+sent[0].SQL, sent[0].Args...).Scan(&encoded); err != nil {
		t.Fatalf("explain the read: %v", err)
	}
	var plans []struct {
		Plan json.RawMessage `json:"Plan"`
	}
	if err := json.Unmarshal(encoded, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the read's plan: %v (%s)", err, encoded)
	}
	for _, index := range []string{"artifact_reviews_person_newest", "artifact_reviews_parent_owner"} {
		if !apitest.PlanReadsIndex(t, plans[0].Plan, index) {
			t.Errorf("the read does not go through %s:\n%s", index, encoded)
		}
	}
}
