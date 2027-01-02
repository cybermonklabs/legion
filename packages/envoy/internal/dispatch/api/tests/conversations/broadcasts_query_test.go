//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheBroadcastReadsTakeTheirQuery(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	newest := make([]string, 3)
	for index := range newest {
		created := apitest.PostBroadcast(t, handler, map[string]any{
			"body": "**Stand** down.", "delivery": "btw", "session_ids": []string{"planner"},
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create a broadcast: status=%d body=%s", created.Code, created.Body)
		}
		newest[len(newest)-1-index] = apitest.DecodeBody[apitest.BroadcastResponse](t, created).ID
	}
	one := "/api/v2/broadcasts/" + newest[0]

	type page struct {
		Items []struct {
			ID         string `json:"id"`
			Recipients int    `json:"recipients"`
		} `json:"items"`
		Total int     `json:"total"`
		Next  *string `json:"next"`
	}
	read := func(t *testing.T, address string) (ids []string, answer page) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, "alice")
		var members map[string]json.RawMessage
		if err := errors.Join(json.Unmarshal(response.Body.Bytes(), &answer), json.Unmarshal(response.Body.Bytes(), &members)); err != nil || response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s: %v, want 200", address, response.Code, response.Body, err)
		}
		if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, []string{"items", "next", "total"}) || answer.Items == nil || answer.Total != len(newest) {
			t.Errorf("GET %s answers the members %q and the total %d, want items, which is never null, next and the total %d", address, got, answer.Total, len(newest))
		}
		for _, item := range answer.Items {
			ids = append(ids, item.ID)
			if item.Recipients != 1 {
				t.Errorf("%s has %d recipients, want 1", item.ID, item.Recipients)
			}
		}
		return ids, answer
	}
	for query, want := range map[string][]string{"": newest, "?limit=200": newest, "?limit=3": newest, "?limit=0": nil} {
		if ids, answer := read(t, "/api/v2/broadcasts"+query); !slices.Equal(ids, want) || answer.Next != nil {
			t.Errorf("the query %q reads %v and the next page %v, want %v and none", query, ids, answer.Next, want)
		}
	}
	for limit := 1; limit <= 2; limit++ {
		var pages []string
		for address := new("/api/v2/broadcasts?limit=" + strconv.Itoa(limit)); address != nil; {
			if len(pages) >= len(newest) {
				t.Fatalf("pages of %d repeat a broadcast at %s", limit, *address)
			}
			ids, answer := read(t, *address)
			if len(ids) != limit && answer.Next != nil {
				t.Fatalf("a page of %d rows at limit %d names a next page", len(ids), limit)
			}
			pages, address = append(pages, ids...), answer.Next
		}
		if !slices.Equal(pages, newest) {
			t.Errorf("the pages of %d hold %v, want %v", limit, pages, newest)
		}
	}

	for _, trees := range []string{"", "0", "1"} {
		for _, path := range []string{"/api/v2/broadcasts", one} {
			t.Run("trees "+trees+" of "+path, func(t *testing.T) {
				request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice")
				request.Header.Set("Dispatch-Trees", trees)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				var answer map[string]json.RawMessage
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s: %v, want 200", response.Code, response.Body, err)
				}
				if path != one {
					var items []map[string]json.RawMessage
					if err := json.Unmarshal(answer["items"], &items); err != nil {
						t.Fatal(err)
					}
					answer = items[0]
				} else {
					var recipients []struct{ Message map[string]json.RawMessage }
					if err := json.Unmarshal(answer["recipients"], &recipients); err != nil || len(recipients) != 1 {
						t.Fatalf("the read holds the recipients %s: %v, want one", answer["recipients"], err)
					}
					if _, parsed := recipients[0].Message["body_tree"]; parsed != (trees == "1") {
						t.Errorf("the recipient's message has a tree: %t, want %t", parsed, trees == "1")
					}
				}
				if _, parsed := answer["body_tree"]; parsed != (trees == "1") {
					t.Errorf("the broadcast has a tree: %t, want %t", parsed, trees == "1")
				}
			})
		}
	}

	for _, test := range []struct {
		name, path  string
		status      int
		code, input string
	}{
		{"a limit below 0", "/api/v2/broadcasts?limit=-1", http.StatusBadRequest, "INVALID_INPUT", "limit"},
		{"too many rows", "/api/v2/broadcasts?limit=201", http.StatusBadRequest, "INVALID_INPUT", "limit"},
		{"a limit that is no number", "/api/v2/broadcasts?limit=x", http.StatusBadRequest, "INVALID_INPUT", "limit"},
		{"a limit of no value", "/api/v2/broadcasts?limit=", http.StatusBadRequest, "INVALID_INPUT", "limit"},
		{"a limit two times", "/api/v2/broadcasts?limit=1&limit=2", http.StatusBadRequest, "INVALID_INPUT", "limit"},
		{"an offset, which the list does not have", "/api/v2/broadcasts?offset=1", http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "offset"},
		{"a token that is none", "/api/v2/broadcasts?page_token=x", http.StatusBadRequest, "PAGE_TOKEN_INVALID", "page_token"},
		{"a key that the list does not have", "/api/v2/broadcasts?author=alice", http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "author"},
		{"a key of the list on the read of one", one + "?limit=1", http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "limit"},
		{"an id that no broadcast has", "/api/v2/broadcasts/00000000-0000-4000-8000-000000000000", http.StatusNotFound, "BROADCAST_NOT_FOUND", ""},
		{"an id that is no uuid", "/api/v2/broadcasts/first", http.StatusNotFound, "BROADCAST_NOT_FOUND", ""},
	} {
		t.Run("refuses "+test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, test.path, nil, "alice")
			var refusal struct{ Code, Error string }
			if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("status=%d body=%s: %v", response.Code, response.Body, err)
			}
			if response.Code != test.status || refusal.Code != test.code || refusal.Error == "" || !strings.Contains(refusal.Error, test.input) {
				t.Errorf("status=%d body=%s, want %d %s that names %q", response.Code, response.Body, test.status, test.code, test.input)
			}
		})
	}
}
