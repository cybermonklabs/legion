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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	const route = "/api/v2/me/reviews"
	at := func(when time.Time) string { return url.QueryEscape(when.Format(time.RFC3339Nano)) }
	second := reviews[2].CreatedAt
	for _, want := range []struct {
		query         string
		rows          []int
		total         int
		limit, offset int
	}{
		{"", []int{3, 2, 1, 0}, 4, 50, 0},
		{"?limit=1&offset=1", []int{2}, 4, 1, 1},
		{"?offset=4", nil, 4, 50, 4},
		{"?project=TEST&offset=9", nil, 2, 50, 9},
		{"?from=" + at(second), []int{3, 2}, 2, 50, 0},
		{"?to=" + at(second), []int{1, 0}, 2, 50, 0},
		{"?from=" + at(second.Add(time.Nanosecond)), []int{3}, 1, 50, 0},
		{"?to=" + at(second.Add(time.Nanosecond)), []int{2, 1, 0}, 3, 50, 0},
		{"?from=" + at(reviews[1].CreatedAt) + "&to=" + at(second), []int{1}, 1, 50, 0},
		{"?from=" + at(second) + "&to=" + at(second), nil, 0, 50, 0},
		{"?project=OTHER", []int{3, 2}, 2, 50, 0},
		{"?project=TEST&project=OTHER", []int{3, 2, 1, 0}, 4, 50, 0},
		{"?root=" + root.Key, []int{1, 0}, 2, 50, 0},
		{"?root=" + child.Key, []int{1}, 1, 50, 0},
		{"?through_token=true", []int{1}, 1, 50, 0},
		{"?through_token=false", []int{3, 2, 0}, 3, 50, 0},
		{"?token_name=review-reader", []int{1}, 1, 50, 0},
		{"?token_name=absent", nil, 0, 50, 0},
		{"?project=TEST&root=" + root.Key + "&through_token=true&token_name=review-reader&from=" + at(reviews[1].CreatedAt) + "&to=" + at(second), []int{1}, 1, 50, 0},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, route+want.query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("GET %s%s: %d %s", route, want.query, response.Code, response.Body)
			continue
		}
		page := apitest.DecodeBody[core.PageForTest[core.MyReviewRead]](t, response)
		var got, ids []string
		for _, item := range page.Items {
			got = append(got, item.ID)
			if item.Document.ID != item.ArtifactID || item.Document.Name == "" || item.Document.Project == "" || item.Document.Slug == "" ||
				item.State != "changes_requested" || item.Version != 1 || item.Actor.ID != "alice" || item.Ref == "" || item.CreatedAt.IsZero() {
				t.Errorf("GET %s%s: item = %+v, want alice's changes_requested of version 1 with its document and ref", route, want.query, item)
			}
			if item.ID == reviews[1].ID && (item.Actor.Act == nil || item.Actor.Act.TokenName != "review-reader" || item.Root != root.Key || item.Project != "TEST") {
				t.Errorf("GET %s%s: the child's review = %+v, want its token, its project and the tree's root %s", route, want.query, item, root.Key)
			}
		}
		for _, index := range want.rows {
			ids = append(ids, reviews[index].ID)
		}
		if page.Items == nil || !slices.Equal(got, ids) || page.Total != want.total || page.Limit != want.limit || page.Offset != want.offset {
			t.Errorf("GET %s%s = %s; want items %v, total %d, limit %d, offset %d", route, want.query, response.Body, ids, want.total, want.limit, want.offset)
		}
	}
	for query, code := range map[string]apicode.Code{
		"?since=" + at(second):                             apicode.QueryKeyUnknown,
		"?until=" + at(second):                             apicode.QueryKeyUnknown,
		"?from=" + at(second.Add(1)) + "&to=" + at(second): apicode.InvalidQuery,
		"?from=bad":          apicode.InvalidQuery,
		"?through_token=yes": apicode.InvalidQuery,
		"?root=":             apicode.InvalidQuery,
		"?limit=201":         apicode.InvalidLimit,
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, route+query, nil, "alice")
		if refused, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || refused != code.Name() {
			t.Errorf("GET %s%s: %d %s, want 400 %s", route, query, response.Code, response.Body, code.Name())
		}
	}
	refused := apitest.SessionRequest(t, handler, http.MethodGet, route, nil)
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() {
		t.Errorf("shared credential: %d %s, want 403 %s", refused.Code, refused.Body, apicode.OAuthScopeRequired.Name())
	}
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
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/reviews", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("history: %d %s", response.Code, response.Body)
		}
		page := apitest.DecodeBody[core.PageForTest[model.ArtifactReview]](t, response)
		got := make([]string, len(page.Items))
		for index, item := range page.Items {
			got[index] = item.ID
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

func TestAPagePastTheLastReviewCountsTheReviewsOfItsOwnMoment(t *testing.T) {
	t.Parallel()
	between := storetest.NewCommitBetweenReads("with mine as materialized")
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: between})
	first := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed before the read", "A spec").PrimaryArtifactID
	second := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed inside the read", "A spec").PrimaryArtifactID
	apitest.ReviewDocument(t, handler, first, "alice", "approved", "")
	total := func(query string) int {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/reviews"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list alice's reviews: status=%d body=%s", response.Code, response.Body)
		}
		return apitest.DecodeBody[core.PageForTest[core.MyReviewRead]](t, response).Total
	}
	between.Arm(func() { apitest.ReviewDocument(t, handler, second, "alice", "approved", "") })
	if got := total("?offset=5"); !between.Fired() || got != 1 {
		t.Errorf("a page past the end counts %d reviews (one stored inside the read: %t), want the 1 of the read's own moment", got, between.Fired())
	}
	if got := total("?offset=5"); got != 2 {
		t.Errorf("the next page past the end counts %d reviews, want 2", got)
	}
}

func TestMyReviewsFindsAPersonsReviewsByTheirIndexes(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementArgsRecorder{}
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: recorder})
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed", "A spec").PrimaryArtifactID
	apitest.ReviewDocument(t, handler, spec, "alice", "approved", "")
	testserver.MakeProjectPrivate(t, database, deps, "TEST")
	if listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/reviews", nil, "alice"); listed.Code != http.StatusOK {
		t.Fatalf("list alice's reviews: status=%d body=%s", listed.Code, listed.Body)
	}
	sent := recorder.Matching("from artifact_reviews review", "user_threads_login")
	if len(sent) != 1 {
		t.Fatalf("the route sent %d statements that find a person's reviews, want 1", len(sent))
	}
	if len(sent[0].Args) != 4 {
		t.Fatalf("the read binds %d arguments, want the person, the page and the viewer, so the plan holds no access rule", len(sent[0].Args))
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
