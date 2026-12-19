package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestV2CallerReviewsKeepOwnershipStoredVersionsFiltersAndExactTotals(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	root := createInteractionIssue(t, handler, "TEST", "Direct review root", "A spec")
	child := createAnswerListIssue(t, handler, "Direct review child")
	leaf := createAnswerListIssue(t, handler, "Direct review leaf")
	other := createInteractionIssue(t, handler, "OTHER", "Review outside the tree", "A spec")
	standalone := createProjectDocument(t, handler, "OTHER", "Standalone reviewed document", "# Standalone\n")
	for _, link := range [][2]string{{child.Key, root.Key}, {leaf.Key, child.Key}} {
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+link[0], map[string]any{"parent": link[1]}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("parent: %d %s", response.Code, response.Body)
		}
	}
	reviseDocument(t, handler, root.PrimaryArtifactID, "A spec", "A second spec", 2)
	token := mintPersonalToken(t, handler, "alice", "review-reader", []string{model.ScopePerson, model.ScopeApprove})
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	artifacts := []string{root.PrimaryArtifactID, child.PrimaryArtifactID, leaf.PrimaryArtifactID, other.PrimaryArtifactID, standalone.ID}
	var reviews []model.ArtifactReview
	for index, artifact := range artifacts {
		body := map[string]any{"state": "changes_requested", "reason": "Recorded direct review"}
		var response *httptest.ResponseRecorder
		if index == 1 {
			response = agentRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", body, token.Token)
		} else {
			response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", body, "alice")
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("review: %d %s", response.Code, response.Body)
		}
		review := decodeBody[model.ArtifactReview](t, response)
		reviews = append(reviews, review)
		seedExec(t, database, "deterministic review event time", `update events e set created_at=$2
			from artifact_reviews r join artifacts ar on ar.id=r.artifact_id
			where r.id=$1 and e.seq=r.event_seq and
			((ar.issue_key is not null and e.issue_key=ar.issue_key) or
			 (ar.issue_key is null and e.artifact_id=ar.id))`, review.ID, at.Add(time.Duration(index)*time.Microsecond))
	}
	legacyIDs := []string{"ffffffff-ffff-4fff-8fff-ffffffffffff", "00000000-0000-4000-8000-000000000001"}
	for index, id := range legacyIDs {
		var carries any
		version := 1
		if index == 0 {
			version, carries = 2, 1
		}
		seedExec(t, database, "legacy direct review without an event", `insert into artifact_reviews
			(id, artifact_id, version, state, kind, actor, reason, carries_version, created_at)
			values ($1, $2, $3, 'approved', 'person', '{"kind":"user","id":" ALICE "}', null, $4, $5)`,
			id, root.PrimaryArtifactID, version, carries, at.Add(-time.Second))
		reviews = append(reviews, model.ArtifactReview{ID: id})
	}
	// These stored rows must never appear, even when all other filters match.
	seedExec(t, database, "a plan review attributed to the same user", `insert into artifact_reviews
		(artifact_id, version, state, kind, actor, carries_version) values ($1, 2, 'approved', 'plan_review',
		'{"kind":"user","id":"alice"}', null)`, root.PrimaryArtifactID)
	seedExec(t, database, "a non-user person-kind review", `insert into artifact_reviews
		(artifact_id, version, state, kind, actor, carries_version) values ($1, 2, 'approved', 'person',
		'{"kind":"session","id":"alice"}', null)`, root.PrimaryArtifactID)
	bob := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+standalone.ID+"/reviews", map[string]any{"state": "approved"}, "bob")
	if bob.Code != http.StatusCreated {
		t.Fatalf("other person's review: %d %s", bob.Code, bob.Body)
	}
	requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+other.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": sessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("approval request: %d %s", requested.Code, requested.Body)
	}
	approved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+other.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved"}, "alice")
	if approved.Code != http.StatusCreated || decodeBody[model.ArtifactReview](t, approved).AskID == nil {
		t.Fatalf("review through approval ask: %d %s", approved.Code, approved.Body)
	}
	stamp := func(nanos int) string { return url.QueryEscape(at.Add(time.Duration(nanos)).Format(time.RFC3339Nano)) }
	for _, tc := range []struct {
		query string
		want  []int
	}{
		{"", []int{4, 3, 2, 1, 0, 5, 6}},
		{"project=TEST&project=OTHER", []int{4, 3, 2, 1, 0, 5, 6}},
		{"project=OTHER", []int{4, 3}},
		{"root=" + root.Key, []int{2, 1, 0, 5, 6}},
		{"root=" + child.Key, []int{2, 1}},
		{"through_token=true", []int{1}},
		{"through_token=false", []int{4, 3, 2, 0, 5, 6}},
		{"token_name=review-reader", []int{1}},
		{"project=TEST&root=" + child.Key + "&through_token=true&token_name=review-reader&from=" + stamp(1000) + "&to=" + stamp(2000), []int{1}},
		{"from=" + stamp(1000) + "&to=" + stamp(2000), []int{1}},
		{"from=" + stamp(1500), []int{4, 3, 2}},
		{"from=" + stamp(0) + "&to=" + stamp(2500), []int{2, 1, 0}},
		{"from=" + stamp(1000) + "&to=" + stamp(1000), nil},
		{"from=" + stamp(1100) + "&to=" + stamp(1900), nil},
		{"project=NONE", nil}, {"root=TEST-999999", nil}, {"token_name=absent", nil},
		{"through_token=false&token_name=review-reader", nil},
	} {
		t.Run(tc.query, func(t *testing.T) {
			query, err := url.ParseQuery(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			query.Set("limit", "1")
			for offset := 0; offset <= len(tc.want)+1; offset++ {
				query.Set("offset", fmt.Sprint(offset))
				got := readCallerHistoryV2[model.MyReviewRow](t, handler, "reviews", query)
				if got.Total != len(tc.want) || got.Limit != 1 || got.Offset != offset || got.Items == nil {
					t.Fatalf("%s: %+v, want total %d", query.Encode(), got, len(tc.want))
				}
				if offset >= len(tc.want) {
					if len(got.Items) != 0 {
						t.Fatalf("beyond selected rows: %+v", got)
					}
					continue
				}
				index := tc.want[offset]
				if len(got.Items) != 1 || got.Items[0].ID != reviews[index].ID {
					t.Fatalf("%s: %+v, want review %s", query.Encode(), got, reviews[index].ID)
				}
				row := got.Items[0]
				if row.Kind != "person" || row.Actor.Kind != "user" || model.CanonicalLogin(row.Actor.ID) != "alice" || row.AskID != nil ||
					row.Document.ID != row.ArtifactID || row.Document.Project == "" || row.Document.Name == "" || row.Document.Slug == "" ||
					!strings.HasSuffix(row.Ref, fmt.Sprintf("@v%d", row.Version)) {
					t.Fatalf("review ownership or values lost: %+v", row)
				}
				if index < 3 || index >= 5 {
					if row.Project != "TEST" || row.Root != root.Key {
						t.Fatalf("issue document context: %+v", row)
					}
				}
				if index == 4 && (row.Project != "" || row.Root != "") {
					t.Fatalf("standalone document acquired issue context: %+v", row)
				}
				if index == 1 && (row.Actor.Act == nil || row.Actor.Act.TokenName != "review-reader") {
					t.Fatalf("recorded act lost: %+v", row)
				}
				if index == 5 && (row.Version != 2 || row.CarriesVersion == nil || *row.CarriesVersion != 1 || row.Reason != nil) {
					t.Fatalf("stored version was replaced by carried version: %+v", row)
				}
				if index != 5 && row.CarriesVersion != nil {
					t.Fatalf("ordinary review acquired a carry: %+v", row)
				}
			}
		})
	}
	v1 := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews", nil, "alice")
	v2 := readCallerHistoryV2[model.MyReviewRow](t, handler, "reviews", nil)
	if v1.Code != http.StatusOK || !reflect.DeepEqual(decodeBody[model.MyReviewsResponse](t, v1).Rows, v2.Items) {
		t.Fatalf("shared row construction differs: v1=%s v2=%+v", v1.Body, v2)
	}
	if !strings.Contains(v1.Header().Get("Link"), "/api/v2/me/reviews") {
		t.Fatalf("review successor: %s", v1.Header().Get("Link"))
	}
}
