//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestTheBroadcastReadsTakeTheirQuery sends the list of the broadcasts and the read of one each form
// of a query: what they read, with their trees and without, and with which code they refuse the rest.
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

	for _, test := range []struct {
		name, query   string
		want          []string
		limit, offset int
	}{
		{"no query", "", newest, 50, 0},
		{"the most rows", "?limit=200", newest, 200, 0},
		{"a page", "?limit=1&offset=1", newest[1:2], 1, 1},
		{"a page past the end", "?offset=3", nil, 50, 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/broadcasts"+test.query, nil, "alice")
			var page struct {
				Items []struct {
					ID         string `json:"id"`
					Recipients int    `json:"recipients"`
				} `json:"items"`
				Total, Limit, Offset int
			}
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s: %v, want 200", response.Code, response.Body, err)
			}
			var ids []string
			for _, item := range page.Items {
				ids = append(ids, item.ID)
				if item.Recipients != 1 {
					t.Errorf("%s has %d recipients, want 1", item.ID, item.Recipients)
				}
			}
			if !slices.Equal(ids, test.want) || page.Items == nil || page.Total != len(newest) || page.Limit != test.limit || page.Offset != test.offset {
				t.Errorf("read %v of %d, limit %d, offset %d; want %v of %d, limit %d, offset %d",
					ids, page.Total, page.Limit, page.Offset, test.want, len(newest), test.limit, test.offset)
			}
		})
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
		{"no rows", "/api/v2/broadcasts?limit=0", http.StatusBadRequest, "INVALID_INPUT", "limit"},
		{"too many rows", "/api/v2/broadcasts?limit=201", http.StatusBadRequest, "INVALID_INPUT", "limit"},
		{"a limit that is no number", "/api/v2/broadcasts?limit=x", http.StatusBadRequest, "INVALID_INPUT", "limit"},
		{"a limit of no value", "/api/v2/broadcasts?limit=", http.StatusBadRequest, "INVALID_INPUT", "limit"},
		{"an offset below 0", "/api/v2/broadcasts?offset=-1", http.StatusBadRequest, "INVALID_INPUT", "offset"},
		{"an offset two times", "/api/v2/broadcasts?offset=1&offset=2", http.StatusBadRequest, "INVALID_INPUT", "offset"},
		{"a key that the list does not have", "/api/v2/broadcasts?author=alice", http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "author"},
		{"a key of the list on the read of one", one + "?limit=1", http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "limit"},
		{"an id that no broadcast has", "/api/v2/broadcasts/00000000-0000-4000-8000-000000000000", http.StatusNotFound, "BROADCAST_NOT_FOUND", ""},
		{"an id that is no uuid", "/api/v2/broadcasts/first", http.StatusNotFound, "BROADCAST_NOT_FOUND", ""},
	} {
		t.Run("refuses "+test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, test.path, nil, "alice")
			var refusal struct{ Code, Error, Input string }
			if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("status=%d body=%s: %v", response.Code, response.Body, err)
			}
			if response.Code != test.status || refusal.Code != test.code || refusal.Input != test.input || refusal.Error == "" {
				t.Errorf("status=%d body=%s, want %d %s of the input %q", response.Code, response.Body, test.status, test.code, test.input)
			}
		})
	}
}
