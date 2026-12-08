package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestThreadPageRefusesAQueryItCannotAnswerExactly(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "PROJ", "Thread query refusals", "A spec")
	const at = "2025-01-01T00:00:00.000000Z"
	const id = "ab000000-0000-4000-8000-000000000001"
	type refusalCase struct{ query, key string }
	common := []refusalCase{
		{"order=created", "order"}, {"order=", "order"},
		{"order=activity&limit=0", "limit"}, {"order=activity&limit=101", "limit"},
		{"order=activity&limit=abc", "limit"},
		{"limit=20", "limit"},
		{"before=" + at + "," + id, "before"},
		{"order=activity&before=yesterday", "before"},
		{"order=activity&before=" + at + ",nope", "before"},
		{"order=activity&before=2025-01-01T00:00:00.000000," + id, "before"},
		{"order=activity&before=2025-01-01T00:00:00.000000%2B00:00," + id, "before"},
		{"order=activity&before=2025-01-01T00:00:00.0000000Z," + id, "before"},
		{"order=activity&before=" + at + "," + strings.ToUpper(id), "before"},
		{"author=x", "author"}, {"order=activity&author=", "author"},
	}
	repeated := []refusalCase{
		{"order=activity&order=activity", "order"},
		{"order=activity&limit=20&limit=20", "limit"},
		{"order=activity&before=" + at + "," + id + "&before=" + at + "," + id, "before"},
		{"order=activity&author=x&author=x", "author"},
	}
	for _, route := range []string{"comments", "messages", "asks"} {
		t.Run(route, func(t *testing.T) {
			cases := append(slices.Clone(common), refusalCase{"order=activity&person=out", "person"})
			switch route {
			case "asks":
				cases = append(cases, refusalCase{"order=activity&person=in", "person"})
			case "comments":
				cases = append(cases, refusalCase{"order=activity&person=none", "person"})
			case "messages":
				cases = append(cases, refusalCase{"person=in", "person"})
			}
			assertRefusal := func(c refusalCase, repeats bool) {
				t.Run(c.query, func(t *testing.T) {
					response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/"+route+"?"+c.query, nil, "alice")
					if response.Code != http.StatusBadRequest {
						t.Fatalf("status = %d, want 400: %s", response.Code, response.Body)
					}
					refusal := decodeBody[map[string]any](t, response)
					message, _ := refusal["error"].(string)
					if refusal["code"] != "INVALID_QUERY" || !strings.Contains(message, c.key) {
						t.Fatalf("refusal = %v, want INVALID_QUERY naming %q", refusal, c.key)
					}
					if _, holdsThreads := refusal["threads"]; holdsThreads {
						t.Fatalf("refusal = %v, want no threads", refusal)
					}
					if repeats {
						if why := notTheRepeatRefusal(response, c.key); why != "" {
							t.Fatal(why)
						}
					}
				})
			}
			for _, c := range cases {
				assertRefusal(c, false)
			}
			for _, c := range append(slices.Clone(repeated), refusalCase{"order=activity&person=in&person=in", "person"}) {
				assertRefusal(c, true)
			}
		})
	}
	for _, c := range []struct{ query, code string }{{"state=bad", "INVALID_ASK_STATE"}, {"thread=bad", "INVALID_ASK_THREAD"}} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?order=bad&"+c.query, nil, "alice")
		refusal := decodeBody[map[string]any](t, response)
		if response.Code != http.StatusBadRequest || refusal["code"] != c.code {
			t.Errorf("%s with invalid order: %d %s, want 400 %s", c.query, response.Code, response.Body, c.code)
		}
		if _, holdsThreads := refusal["threads"]; holdsThreads {
			t.Errorf("%s with invalid order: refusal = %v, want no threads", c.query, refusal)
		}
	}
}
