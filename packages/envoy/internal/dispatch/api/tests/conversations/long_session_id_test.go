package conversations_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAWriteToASessionIDLongerThanAnyIsRefusedBeforeItIsStored: each route that takes the session to
// send to answers an id one byte past store.MaxSessionIDBytes with 400 and the bound, and stores no
// post. A post to an id at the bound is taken.
func TestAWriteToASessionIDLongerThanAnyIsRefusedBeforeItIsStored(t *testing.T) {
	t.Parallel()
	live, sent := true, []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Long session ids", "before")
	posts := func(t *testing.T) (count int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from comments`).Scan(&count); err != nil {
			t.Fatalf("count the posts: %v", err)
		}
		return count
	}
	longest, tooLong := strings.Repeat("a", store.MaxSessionIDBytes), strings.Repeat("a", store.MaxSessionIDBytes+1)
	refusal := fmt.Sprintf("a session id has at most %d bytes, and this one has %d", store.MaxSessionIDBytes, len(tooLong))
	for _, row := range []struct {
		name, method, route, code string
		input                     map[string]any
	}{
		{"a mention of an issue's comment", http.MethodPost, "/api/v2/issues/" + issue.Key + "/comments", "MENTION_INPUT",
			map[string]any{"body": "hi", "delivery": "btw", "mentions": []map[string]any{{"target": "session:" + tooLong}}}},
		{"a mention in the body", http.MethodPost, "/api/v2/issues/" + issue.Key + "/comments", "MENTION_INPUT",
			map[string]any{"body": "[a](dispatch://agent/" + tooLong + ") please look."}},
		{"a direct post", http.MethodPost, "/api/v2/agents/" + tooLong + "/comments", "MENTION_INPUT",
			map[string]any{"body": "hi", "delivery": "btw"}},
		{"a message of /api/v1", http.MethodPost, "/api/v1/issues/" + issue.Key + "/messages", "MESSAGE_INPUT",
			map[string]any{"body": "hi", "delivery": "btw", "target": "session:" + tooLong}},
		{"an agent's message of /api/v1", http.MethodPost, "/api/v1/agents/" + tooLong + "/messages", "MESSAGE_INPUT",
			map[string]any{"body": "hi", "delivery": "btw"}},
		{"a broadcast", http.MethodPost, "/api/v2/broadcasts", "BROADCAST_INPUT",
			map[string]any{"body": "hi", "delivery": "btw", "session_ids": []string{"s1", tooLong}}},
		{"an issue's route", http.MethodPatch, "/api/v1/issues/" + issue.Key, "ROUTE_INVALID",
			map[string]any{"route": "session:" + tooLong}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := posts(t)
			apitest.RequireRefusal(t, row.name, apitest.DispatchRequest(t, handler, row.method, row.route, row.input, "alice"), row.code, refusal)
			if after := posts(t); after != before {
				t.Errorf("the refusal left %d posts, want the %d before it", after, before)
			}
		})
	}
	taken := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "hi", "delivery": "btw", "mentions": []map[string]any{{"target": "session:" + longest}},
	}, "alice")
	testserver.CreatedID(t, taken)
}
