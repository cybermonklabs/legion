package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// If this test fails because it is brittle, delete it.
func TestThreadPageRefusesAQueryItCannotAnswerExactly(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "PROJ", "Thread query refusals", "A spec")
	const at = "2025-01-01T00:00:00.000000Z"
	const id = "ab000000-0000-4000-8000-000000000001"
	const (
		limit  = "one integer from 1 to 100"
		before = "one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID"
		author = "one non-empty login or session ID"
	)
	must := func(key, values string) string { return key + " must be " + values }
	absent := func(key, values string) string {
		return key + " must be absent without order=activity; with it, " + values
	}
	type refusalCase struct{ query, message string }
	common := []refusalCase{
		{"order=created", must("order", "activity")}, {"order=", must("order", "activity")},
		{"order=activity&order=activity", must("order", "activity")},
		{"order=activity&limit=0", must("limit", limit)}, {"order=activity&limit=101", must("limit", limit)},
		{"order=activity&limit=abc", must("limit", limit)}, {"order=activity&limit=20&limit=20", must("limit", limit)},
		{"limit=20", absent("limit", limit)},
		{"before=" + at + "," + id, absent("before", before)},
		{"order=activity&before=yesterday", must("before", before)},
		{"order=activity&before=" + at + ",nope", must("before", before)},
		{"order=activity&before=2025-01-01T00:00:00.000000," + id, must("before", before)},
		{"order=activity&before=2025-01-01T00:00:00.000000%2B00:00," + id, must("before", before)},
		{"order=activity&before=2025-01-01T00:00:00.0000000Z," + id, must("before", before)},
		{"order=activity&before=" + at + "," + strings.ToUpper(id), must("before", before)},
		{"order=activity&before=" + at + "," + id + "&before=" + at + "," + id, must("before", before)},
		{"author=x", absent("author", author)}, {"order=activity&author=", must("author", author)},
		{"order=activity&author=x&author=x", must("author", author)},
	}
	for _, route := range []struct{ name, person string }{
		{"comments", "one value: in"},
		{"messages", "one value: in or none"},
		{"asks", "absent (this route does not take a person filter)"},
	} {
		t.Run(route.name, func(t *testing.T) {
			cases := append(slices.Clone(common),
				refusalCase{"order=activity&person=out", must("person", route.person)},
				refusalCase{"order=activity&person=in&person=in", must("person", route.person)})
			switch route.name {
			case "asks":
				cases = append(cases, refusalCase{"order=activity&person=in", must("person", route.person)})
			case "comments":
				cases = append(cases, refusalCase{"order=activity&person=none", must("person", route.person)})
			case "messages":
				cases = append(cases, refusalCase{"person=in", absent("person", route.person)})
			}
			for _, c := range cases {
				t.Run(c.query, func(t *testing.T) {
					response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/"+route.name+"?"+c.query, nil, "alice")
					if response.Code != http.StatusBadRequest {
						t.Fatalf("status = %d, want 400: %s", response.Code, response.Body)
					}
					refusal := decodeBody[map[string]any](t, response)
					if refusal["code"] != "INVALID_QUERY" || refusal["error"] != c.message || len(refusal) != 2 {
						t.Fatalf("refusal = %v, want INVALID_QUERY saying %q, without threads", refusal, c.message)
					}
				})
			}
		})
	}
	for _, c := range []struct{ query, code string }{{"state=bad", "INVALID_ASK_STATE"}, {"thread=bad", "INVALID_ASK_THREAD"}} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?order=bad&"+c.query, nil, "alice")
		if response.Code != http.StatusBadRequest || decodeBody[map[string]any](t, response)["code"] != c.code {
			t.Errorf("%s with invalid order: %d %s, want 400 %s", c.query, response.Code, response.Body, c.code)
		}
	}
}

func TestConversationUnreadCountsOnlyMatchingThreads(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	old := createReferenceAPIComment(t, handler, issue.Key, "An old thread")
	closed := createReferenceAPIComment(t, handler, issue.Key, "A resolved thread")
	question := createReferenceAPIAsk(t, handler, issue.Key, "An open question")
	since := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	if _, err := database.Pool.Exec(t.Context(), `update comments set created_at = $1 where id = $2`, since.Add(-time.Hour), old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update comments set resolved = true where id = $1`, closed.ID); err != nil {
		t.Fatal(err)
	}
	for _, reply := range []map[string]string{
		{"body": "The reply that makes the old thread unread", "reply_to": old.ID},
		{"body": "A second reply must not add a thread", "reply_to": old.ID},
		{"body": "A question reply must not add a comment thread", "ask_id": question.ID},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", reply, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create reply: %d %s", response.Code, response.Body)
		}
	}

	path := "/api/v1/issues/" + issue.Key + "/conversation-unread?since=" + since.Format(time.RFC3339)
	for _, c := range []struct {
		filter string
		want   int
	}{{"all", 3}, {"open", 2}, {"closed", 1}} {
		t.Run(c.filter, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodGet, path+"&filter="+c.filter, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("unread count: %d %s", response.Code, response.Body)
			}
			if got := decodeBody[int](t, response); got != c.want {
				t.Errorf("count = %d, want %d", got, c.want)
			}
		})
	}
}

func TestConversationUnreadComparesEachTimeAtTheCutoffsNanosecond(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	micro := time.Now().Add(-time.Hour).UTC().Truncate(time.Second).Add(time.Microsecond)
	for _, offset := range []time.Duration{100, 900} {
		question := createReferenceAPIAsk(t, handler, issue.Key, "A question answered "+offset.String()+" into the microsecond")
		if _, err := database.Pool.Exec(t.Context(), `
			update asks set node_kind = null, node_address = null, state = 'answered', created_at = $2,
			       answer = jsonb_build_object('user', 'alice', 'at', $3::text)
			 where id = $1::uuid
		`, question.ID, micro.Add(-time.Hour), micro.Add(offset).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		cutoff time.Duration
		want   int
	}{{0, 2}, {100, 2}, {500, 1}, {900, 1}, {901, 0}} {
		since := micro.Add(c.cutoff).Format(time.RFC3339Nano)
		t.Run(since, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/conversation-unread?since="+since+"&filter=all", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("unread count: %d %s", response.Code, response.Body)
			}
			if got := decodeBody[int](t, response); got != c.want {
				t.Errorf("count = %d, want %d", got, c.want)
			}
		})
	}
}
