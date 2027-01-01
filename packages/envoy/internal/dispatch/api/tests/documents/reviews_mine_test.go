//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedMyReviews(t *testing.T) (handler http.Handler, rootKey, childKey string, reviews []model.ArtifactReview) {
	t.Helper()
	handler, _ = testserver.NewTestHandlerWithStore(t)
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "Review root", "A spec")
	child := apitest.CreateAnswerListIssue(t, handler, "Review child")
	other := apitest.CreateInteractionIssue(t, handler, "OTHER", "Other review", "A spec")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": root.Key}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("parent: %d %s", response.Code, response.Body)
	}
	standalone := testserver.CreateProjectDocument(t, handler, "OTHER", "Independent review", "# Review\n")
	token := apitest.MintPersonalToken(t, handler, "alice", "review-reader", []string{model.ScopePerson, model.ScopeApprove})
	for index, artifact := range []string{root.PrimaryArtifactID, child.PrimaryArtifactID, other.PrimaryArtifactID, standalone.ID} {
		body := map[string]any{"state": "changes_requested", "reason": "Keep the reason"}
		var response *httptest.ResponseRecorder
		if index == 1 {
			response = apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact+"/reviews", body, token.Token)
		} else {
			response = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact+"/reviews", body, "alice")
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("review: %d %s", response.Code, response.Body)
		}
		reviews = append(reviews, apitest.DecodeBody[model.ArtifactReview](t, response))
	}
	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+other.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request: %d %s", requested.Code, requested.Body)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+other.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("approve ask: %d %s", response.Code, response.Body)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+standalone.ID+"/reviews", map[string]any{"state": "approved"}, "bob"); response.Code != http.StatusCreated {
		t.Fatalf("bob review: %d %s", response.Code, response.Body)
	}
	return handler, root.Key, child.Key, reviews
}

func TestMyReviewsFilters(t *testing.T) {
	t.Parallel()
	handler, rootKey, childKey, reviews := seedMyReviews(t)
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
			if want == 1 && (row.Actor.Act == nil || row.Actor.Act.TokenName != "review-reader" || row.Root != rootKey || row.Project != "TEST") {
				t.Fatalf("review provenance/tree = %+v", row)
			}
		}
	}
	require("", 3, 2, 1, 0)
	require("?root="+rootKey, 1, 0)
	require("?root="+childKey, 1)
	require("?through_token=no", 3, 2, 0)
	require("?since="+url.QueryEscape(reviews[2].CreatedAt.Format(time.RFC3339Nano)), 3, 2)
	require("?until="+url.QueryEscape(reviews[1].CreatedAt.Format(time.RFC3339Nano)), 1, 0)
	require("?since="+url.QueryEscape(reviews[2].CreatedAt.Add(time.Nanosecond).Format(time.RFC3339Nano)), 3)
	require("?until="+url.QueryEscape(reviews[1].CreatedAt.Add(-time.Nanosecond).Format(time.RFC3339Nano)), 0)
	require("?project=TEST&project=OTHER", 3, 2, 1, 0)
	require("?through_token=yes", 1)
	require("?through_token=review-reader", 1)
	require("?project=OTHER", 3, 2)
	require("?root="+childKey+"&through_token=yes", 1)
	require("?project=TEST&root="+rootKey+"&through_token=review-reader&since="+url.QueryEscape(reviews[1].CreatedAt.Format(time.RFC3339Nano))+"&until="+url.QueryEscape(reviews[1].CreatedAt.Format(time.RFC3339Nano)), 1)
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

func TestMyReviewsFiltersOnV2(t *testing.T) {
	t.Parallel()
	handler, rootKey, childKey, reviews := seedMyReviews(t)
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
		{"?root=" + rootKey, []int{1, 0}, 2, 50, 0},
		{"?root=" + childKey, []int{1}, 1, 50, 0},
		{"?through_token=true", []int{1}, 1, 50, 0},
		{"?through_token=false", []int{3, 2, 0}, 3, 50, 0},
		{"?token_name=review-reader", []int{1}, 1, 50, 0},
		{"?token_name=absent", nil, 0, 50, 0},
		{"?project=TEST&root=" + rootKey + "&through_token=true&token_name=review-reader&from=" + at(reviews[1].CreatedAt) + "&to=" + at(second), []int{1}, 1, 50, 0},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, route+want.query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("GET %s%s: %d %s", route, want.query, response.Code, response.Body)
			continue
		}
		page := apitest.DecodeBody[core.PageForTest[documents.MyReviewRead]](t, response)
		var got, ids []string
		for _, item := range page.Items {
			got = append(got, item.ID)
			if item.Document.ID != item.ArtifactID || item.Document.Name == "" || item.Document.Project == "" || item.Document.Slug == "" ||
				item.State != "changes_requested" || item.Version != 1 || item.Actor.ID != "alice" || item.Ref == "" || item.CreatedAt.IsZero() {
				t.Errorf("GET %s%s: item = %+v, want alice's changes_requested of version 1 with its document and ref", route, want.query, item)
			}
			if item.ID == reviews[1].ID && (item.Actor.Act == nil || item.Actor.Act.TokenName != "review-reader" || item.Root != rootKey || item.Project != "TEST") {
				t.Errorf("GET %s%s: the child's review = %+v, want its token, its project and the tree's root %s", route, want.query, item, rootKey)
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
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact+"/reviews", map[string]any{"state": "approved"}, "alice")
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
		for _, version := range []string{"v1", "v2"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/me/reviews", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s history: %d %s", version, response.Code, response.Body)
			}
			page := apitest.DecodeBody[struct{ Rows, Items []model.ArtifactReview }](t, response)
			var got []string
			for _, row := range append(page.Rows, page.Items...) {
				got = append(got, row.ID)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("%s review order=%v want newer owner first %v", version, got, want)
			}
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
	personsReviews := func() []storetest.RecordedStatement {
		return recorder.Matching("from artifact_reviews review", "user_threads_login")
	}
	for _, version := range []string{"v1", "v2"} {
		before := len(personsReviews())
		if listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/me/reviews", nil, "alice"); listed.Code != http.StatusOK {
			t.Fatalf("list alice's reviews at %s: status=%d body=%s", version, listed.Code, listed.Body)
		}
		sent := personsReviews()[before:]
		if len(sent) != 1 {
			t.Fatalf("%s sent %d statements that find a person's reviews, want 1", version, len(sent))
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
		for _, name := range []string{"artifact_reviews_person_newest", "artifact_reviews_parent_owner"} {
			if !apitest.PlanReadsIndex(t, plans[0].Plan, name) {
				t.Errorf("the read of %s does not go through %s:\n%s", version, name, encoded)
			}
		}
	}
}

func TestMyReviewsUsesHistoricalAssignmentBeforeCountingAndPaging(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "Review root", "A spec")
	other := apitest.CreateAnswerListIssue(t, handler, "New review root")
	child := apitest.CreateAnswerListIssue(t, handler, "Assigned child")
	move := func(parent, assignee string) {
		t.Helper()
		apitest.WantStatus(t, "move and assign the child", apitest.DispatchRequest(t, handler,
			http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": parent, "assignee": assignee}, "alice"), http.StatusOK)
	}
	move(root.Key, "alice")
	const route = "/api/v1/me/reviews"
	direct := func(artifact string) model.ArtifactReview {
		t.Helper()
		response := apitest.WantStatus(t, "record a direct review", apitest.DispatchRequest(t, handler,
			http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", map[string]any{"state": "changes_requested", "reason": "Review reason"}, "alice"), http.StatusCreated)
		return apitest.DecodeBody[model.ArtifactReview](t, response)
	}
	independent := testserver.CreateProjectDocument(t, handler, "TEST", "Independent review", "# Review\n")
	older := direct(independent.ID)
	document := testserver.CreateIssueDocument(t, handler, child.Key, "Original review document", "# Child review\n")
	var inherited string
	if err := database.Pool.QueryRow(t.Context(), `insert into artifact_reviews
		(artifact_id, version, state, kind, actor, parent_issue_key)
		values ($1, 1, 'approved', 'parent_owner', '{"kind":"session","id":"parent-session"}', $2)
		returning id::text`, document.ID, root.Key).Scan(&inherited); err != nil {
		t.Fatal(err)
	}
	originalDocument := apitest.DecodeBody[struct {
		Name string `json:"name"`
	}](t, apitest.WantStatus(t, "read the original child document", apitest.DispatchRequest(t, handler,
		http.MethodGet, "/api/v1/artifacts/"+document.ID, nil, "alice"), http.StatusOK)).Name
	if originalDocument == "" {
		t.Fatal("the child document title is missing")
	}
	cut := apitest.DatabaseCut(t, database)
	move(other.Key, "bob")
	newName := "Changed review document name"
	apitest.WantStatus(t, "rename the child document", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/artifacts/"+document.ID, map[string]any{"name": newName}, "alice"), http.StatusOK)
	direct(independent.ID)

	type page struct {
		Rows []struct {
			model.ArtifactReview
			Document model.MyReviewDocument `json:"document"`
			Root     string                 `json:"root"`
		} `json:"rows"`
		Total  int `json:"total"`
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	read := func(path, login string, historical bool) page {
		t.Helper()
		response := apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login), http.StatusOK)
		if historical && response.Header().Get("Dispatch-As-Of") != cut.String() {
			t.Fatalf("%s did not acknowledge the cut: %v", path, response.Header())
		}
		return apitest.DecodeBody[page](t, response)
	}
	window := route + "?until=" + url.QueryEscape(cut.String())
	if got := read(window, "alice", false); got.Total != 1 || len(got.Rows) != 1 || got.Rows[0].ID != older.ID {
		t.Fatalf("the until-only control for Alice should omit the reassigned review: %+v", got)
	}
	if got := read(window, "bob", false); got.Total != 1 || len(got.Rows) != 1 || got.Rows[0].ID != inherited || got.Rows[0].Root != other.Key || got.Rows[0].Document.Name != newName {
		t.Fatalf("the until-only control for Bob should expose the later assignment, parent and title: %+v", got)
	}
	filtered := route + "?project=TEST&root=" + root.Key + "&limit=1"
	if got := read(testserver.WithAsOf(t, filtered, cut), "alice", true); got.Total != 1 || len(got.Rows) != 1 ||
		got.Rows[0].ID != inherited || got.Rows[0].Root != root.Key || got.Rows[0].Document.Name != originalDocument {
		t.Fatalf("historical review = %+v, want the inherited row by original root and title", got)
	}
	if got := read(testserver.WithAsOf(t, route+"?limit=1&offset=1", cut), "alice", true); got.Total != 2 || got.Offset != 1 ||
		len(got.Rows) != 1 || got.Rows[0].ID != older.ID {
		t.Fatalf("historical review page = %+v, want the earlier review and total 2", got)
	}
	if got := read(testserver.WithAsOf(t, filtered+"&offset=1", cut), "alice", true); got.Total != 1 || len(got.Rows) != 0 {
		t.Fatalf("empty review page = %+v, want the count before pagination", got)
	}
	if got := read(testserver.WithAsOf(t, route, cut), "bob", true); got.Total != 0 || len(got.Rows) != 0 {
		t.Fatalf("Bob saw a review he would not have received at the cut: %+v", got)
	}
}

func TestMyReviewsSkipsASequencedReviewWithoutAnEventAtTheCut(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "HIST", "Historical reviews", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "HIST", "Independent review", "# Review\n")
	review := func(artifactID, reason string) model.ArtifactReview {
		t.Helper()
		response := apitest.WantStatus(t, reason, apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+artifactID+"/reviews", map[string]string{"state": "changes_requested", "reason": reason},
			"alice"), http.StatusCreated)
		return apitest.DecodeBody[model.ArtifactReview](t, response)
	}
	older := review(issue.PrimaryArtifactID, "Earlier review")
	newer := review(document.ID, "Later review")
	cut := apitest.DatabaseCut(t, database)
	future := review(document.ID, "Review written after the cut")
	tag, err := database.Pool.Exec(t.Context(), `update artifact_reviews
		set created_at = $2 where id = $1 and event_seq is not null and created_at > $2`, future.ID, cut.Time())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("put only the candidate row at the cut: %d rows, %v", tag.RowsAffected(), err)
	}

	var eventAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select e.created_at
		from artifact_reviews r
		join events e on e.artifact_id = r.artifact_id and e.seq = r.event_seq
		where r.id = $1`, future.ID).Scan(&eventAt); err != nil || !eventAt.After(cut.Time()) {
		t.Fatalf("the candidate's event must be after the cut: %s, %v", eventAt, err)
	}

	const route = "/api/v1/me/reviews?project=HIST&limit=1"
	type page struct {
		Rows   []model.ArtifactReview `json:"rows"`
		Total  int                    `json:"total"`
		Limit  int                    `json:"limit"`
		Offset int                    `json:"offset"`
	}
	read := func(path string, historical bool) page {
		t.Helper()
		response := apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
		if historical && response.Header().Get("Dispatch-As-Of") != cut.String() {
			t.Fatalf("review cut = %q, want %q", response.Header().Get("Dispatch-As-Of"), cut.String())
		}
		return apitest.DecodeBody[page](t, response)
	}
	if present := read(route, false); present.Total != 3 || len(present.Rows) != 1 ||
		present.Rows[0].ID != future.ID || !present.Rows[0].CreatedAt.Equal(cut.Time()) {
		t.Fatalf("present history must show the candidate at the review row's stored time: %+v", present)
	}
	for offset, want := range []model.ArtifactReview{newer, older, {}} {
		path := testserver.WithAsOf(t, route+"&offset="+strconv.Itoa(offset), cut)
		got := read(path, true)
		if got.Total != 2 || got.Limit != 1 || got.Offset != offset {
			t.Fatalf("historical review page %d has the wrong bounds: %+v", offset, got)
		}
		if want.ID == "" {
			if len(got.Rows) != 0 {
				t.Fatalf("the past page after both dated reviews is not empty: %+v", got)
			}
		} else if len(got.Rows) != 1 || got.Rows[0].ID != want.ID || got.Rows[0].ArtifactID != want.ArtifactID ||
			got.Rows[0].Reason == nil || want.Reason == nil || *got.Rows[0].Reason != *want.Reason ||
			got.Rows[0].CreatedAt.After(cut.Time()) {
			t.Fatalf("historical review page %d = %+v, want review %+v", offset, got, want)
		}
	}
}
