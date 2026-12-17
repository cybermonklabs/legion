package api

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func readCallerHistoryV2[T any](t *testing.T, handler http.Handler, kind string, query url.Values) page[T] {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/"+kind+"?"+query.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s %s: %d %s", kind, query.Encode(), response.Code, response.Body)
	}
	return decodeBody[page[T]](t, response)
}

func TestV2CallerAnswersSelectBeforePagingAndKeepContext(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	for _, tc := range []struct {
		query string
		want  []int
	}{
		{"", []int{4, 3, 2, 1, 0}},
		{"project=TEST&project=OTHER", []int{4, 3, 2, 1, 0}},
		{"project=OTHER", []int{4, 3}},
		{"root=" + f.child, []int{2, 1}},
		{"through_token=true", []int{3, 1}},
		{"through_token=false", []int{4, 2, 0}},
		{"token_name=decision-reader", []int{3, 1}},
		{"project=TEST&root=" + f.child + "&through_token=true&token_name=decision-reader&from=2026-01-02T12:00:00Z&to=2026-01-03T12:00:00Z", []int{1}},
		{"from=2026-01-02T12:00:00Z&to=2026-01-03T12:00:00Z", []int{1}},
		{"from=2026-01-03T12:00:00.000000500Z", []int{4, 3}},
		{"to=2026-01-03T12:00:00.000000500Z", []int{2, 1, 0}},
		{"from=2026-01-03T12:00:00Z&to=2026-01-03T12:00:00Z", nil},
		{"from=2026-01-03T12:00:00.000000100Z&to=2026-01-03T12:00:00.000000900Z", nil},
		{"project=NONE", nil}, {"root=TEST-999999", nil}, {"token_name=absent", nil},
		{"through_token=false&token_name=decision-reader", nil},
	} {
		t.Run(tc.query, func(t *testing.T) {
			query, err := url.ParseQuery(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			query.Set("limit", "1")
			for offset := 0; offset <= len(tc.want)+1; offset++ {
				query.Set("offset", fmt.Sprint(offset))
				got := readCallerHistoryV2[displaymodel.MyAnswerItem](t, f.handler, "answers", query)
				if got.Total != len(tc.want) || got.Limit != 1 || got.Offset != offset || got.Items == nil {
					t.Fatalf("%s: %+v, want total %d", query.Encode(), got, len(tc.want))
				}
				if offset >= len(tc.want) {
					if len(got.Items) != 0 {
						t.Fatalf("beyond selected rows: %+v", got)
					}
					continue
				}
				if len(got.Items) != 1 || got.Items[0].AskID != f.asks[tc.want[offset]].ID {
					t.Fatalf("%s: %+v, want ask %s", query.Encode(), got, f.asks[tc.want[offset]].ID)
				}
				row := got.Items[0]
				if row.Answer == nil || !row.Current || row.Kind != "answer" || row.Ref == "" {
					t.Fatalf("answer values were lost: %+v", row)
				}
				index := tc.want[offset]
				if index < 3 && (row.Project != "TEST" || row.Root != f.root) {
					t.Fatalf("issue context was lost: %+v", row)
				}
				if index == 4 && (row.Project != "" || row.Root != "" || row.Owner.Document == nil) {
					t.Fatalf("standalone document acquired issue context: %+v", row)
				}
			}
		})
	}
	// The legacy inclusive interval is unchanged and selects the same seeded instant.
	legacy := getMyAnswers(t, f.handler, "alice", "?since=2026-01-02T12:00:00Z&until=2026-01-03T11:59:59.999999Z")
	if legacy.Total != 1 || legacy.Rows[0].AskID != f.asks[1].ID {
		t.Fatalf("legacy interval: %+v", legacy)
	}
}

func TestV2CallerHistorySeparatesBooleanPresenceAndExactTokenNames(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Boolean token names", "A spec")
	for _, name := range []string{"true", "false"} {
		token := mintPersonalToken(t, handler, "alice", name, []string{model.ScopePerson, model.ScopeApprove})
		ask := createAnswerListAsk(t, handler, issue.Key, "An answer through "+name)
		answered := answerAsToken(t, handler, ask.ID, token.Token, "", map[string]any{"text": name})
		if answered.Code != http.StatusOK {
			t.Fatalf("answer through %s: %d %s", name, answered.Code, answered.Body)
		}
		reviewed := agentRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews",
			map[string]any{"state": "changes_requested", "reason": name}, token.Token)
		if reviewed.Code != http.StatusCreated {
			t.Fatalf("review through %s: %d %s", name, reviewed.Code, reviewed.Body)
		}
		review := decodeBody[model.ArtifactReview](t, reviewed)
		for _, through := range []string{"", "true", "false"} {
			query := url.Values{"token_name": {name}}
			if through != "" {
				query.Set("through_token", through)
			}
			answers := readCallerHistoryV2[displaymodel.MyAnswerItem](t, handler, "answers", query)
			reviews := readCallerHistoryV2[model.MyReviewRow](t, handler, "reviews", query)
			want := 1
			if through == "false" {
				want = 0
			}
			if answers.Total != want || len(answers.Items) != want || reviews.Total != want || len(reviews.Items) != want {
				t.Fatalf("%s: answers=%+v reviews=%+v", query.Encode(), answers, reviews)
			}
			if want == 1 && (answers.Items[0].AskID != ask.ID || reviews.Items[0].ID != review.ID ||
				answers.Items[0].Answer.Act == nil || answers.Items[0].Answer.Act.TokenName != name ||
				reviews.Items[0].Actor.Act == nil || reviews.Items[0].Actor.Act.TokenName != name) {
				t.Fatalf("token name %s was not matched literally: answers=%+v reviews=%+v", name, answers, reviews)
			}
		}
	}
}

func TestV2CallerAnswersKeepRepliesAndIssueDocumentContext(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	posted := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.child+"/comments",
		map[string]any{"ask_id": f.asks[1].ID, "body": "A reply in the selected subtree"}, "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("reply: %d %s", posted.Code, posted.Body)
	}
	reply := decodeBody[model.Comment](t, posted)
	issue := decodeBody[model.Issue](t, dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+f.leaf, nil, "alice"))
	created := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.leaf+"/asks", map[string]any{
		"question": "A question on an issue document", "actor": sessionActor(),
		"anchor": map[string]any{"artifact": issue.PrimaryArtifactID, "quote": "A spec"},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("issue document ask: %d %s", created.Code, created.Body)
	}
	ask := decodeBody[model.Ask](t, created)
	answered := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{"text": "A document answer"}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("issue document answer: %d %s", answered.Code, answered.Body)
	}
	query := url.Values{"root": {f.child}, "through_token": {"false"}, "from": {reply.CreatedAt.Format(time.RFC3339Nano)}}
	got := readCallerHistoryV2[displaymodel.MyAnswerItem](t, f.handler, "answers", query)
	legacy := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers?"+url.Values{
		"root": {f.child}, "through_token": {"no"}, "since": {reply.CreatedAt.Format(time.RFC3339Nano)},
	}.Encode(), nil, "alice")
	v1 := decodeBody[displaymodel.MyAnswersResponse](t, legacy)
	v1Items := make([]displaymodel.MyAnswerItem, len(v1.Rows))
	for index := range v1.Rows {
		v1Items[index] = v1.Rows[index].MyAnswerItem
	}
	if got.Total != 2 || !reflect.DeepEqual(got.Items, v1Items) {
		t.Fatalf("reply/document context differs: v2=%+v v1=%s", got, legacy.Body)
	}
	foundReply, foundDocument := false, false
	for _, row := range got.Items {
		if row.Root != f.root {
			t.Fatalf("whole-tree root lost: %+v", row)
		}
		if row.Reply != nil && row.Reply.ID == reply.ID && row.Reply.Body == "A reply in the selected subtree" {
			foundReply = true
		}
		if row.AskID == ask.ID && row.Kind == "answer" {
			foundDocument = true
		}
	}
	if !foundReply || !foundDocument {
		t.Fatalf("missing history rows: %+v", got)
	}
}

func TestV2CallerHistoryRefusesInvalidAndUndeclaredSelections(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, kind := range []string{"answers", "reviews"} {
		for _, query := range []string{
			"from=bad", "to=bad", "from=2026-01-01T00:00:00Z&from=2026-01-02T00:00:00Z",
			"to=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z",
			"from=2026-01-02T00:00:00Z&to=2026-01-01T00:00:00Z", "through_token=yes", "project=",
		} {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/"+kind+"?"+query, nil, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_QUERY"`) {
				t.Fatalf("%s %s: %d %s", kind, query, response.Code, response.Body)
			}
		}
		for _, query := range []string{"as_of=2026-01-01T00:00:00Z", "unknown=1", "since=2026-01-01T00:00:00Z", "until=2026-01-01T00:00:00Z"} {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/"+kind+"?"+query, nil, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"QUERY_KEY_UNKNOWN"`) {
				t.Fatalf("%s %s: %d %s", kind, query, response.Code, response.Body)
			}
		}
		response := sessionRequest(t, handler, http.MethodGet, "/api/v2/me/"+kind, nil)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"OAUTH_SCOPE_REQUIRED"`) {
			t.Fatalf("scopeless %s: %d %s", kind, response.Code, response.Body)
		}
	}
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/reviews", nil, "alice"); response.Code != http.StatusNotFound {
		t.Fatalf("unpublished reviews alias: %d %s", response.Code, response.Body)
	}
}
