//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// If this test fails because it is brittle, delete it.
func TestV2BulkMarksAndTheV1InboxWritesOfOnePersonAtOnceAllLand(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "RACE", "Marks at once", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	threads := []string{apitest.SeedUnreadThread(t, handler, comments, "Which way?"), apitest.SeedUnreadThread(t, handler, comments, "And then?")}
	var roots []string
	for index := range 2 {
		root, _ := apitest.AgentThread(t, handler, "btw", fmt.Sprintf("Ask %d", index), fmt.Sprintf("Answer %d", index))
		roots = append(roots, root.ID)
	}
	for round := range 10 {
		var replies []string
		for _, thread := range threads {
			apitest.SessionComment(t, handler, comments, map[string]any{"body": fmt.Sprintf("Round %d.", round), "reply_to": thread})
		}
		for _, root := range roots {
			replied := apitest.ReplyTo(t, handler, root, fmt.Sprintf("Round %d, %s.", round, root))
			if replied.Code != http.StatusCreated {
				t.Fatalf("round %d: the session's reply under %s: %d %s", round, root, replied.Code, replied.Body.String())
			}
			replies = append(replies, apitest.DecodeBody[model.Message](t, replied).ID)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		reversed := slices.Clone(replies)
		slices.Reverse(reversed)
		dismissal := map[string]any{"dismiss_through": now, "restore": round%2 == 1}
		writes := map[string]*http.Request{
			"the bulk write under /api/v2": apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
				{"kind": "agent", "id": "s1", "read_through": now, "read_replies": replies},
				{"kind": "thread", "id": threads[1], "read_through": now},
				{"kind": "issue", "id": issue.Key, "pinned": round%2 == 0},
				{"kind": "thread", "id": threads[0], "read_through": now},
			}}, "alice"),
			"the mark-all":  apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"read_through": now}, "alice"),
			"the dismissal": apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/me/inbox/dismiss", dismissal, "alice"),
			"the conversation's state": apitest.NewDispatchRequest(t, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
				"read_through": now, "read_replies": reversed,
			}, "alice"),
		}
		responses := make(map[string]*httptest.ResponseRecorder, len(writes))
		var mu sync.Mutex
		var sending sync.WaitGroup
		for name, write := range writes {
			sending.Go(func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, write)
				mu.Lock()
				defer mu.Unlock()
				responses[name] = response
			})
		}
		sending.Wait()
		for name, response := range responses {
			if response.Code != http.StatusOK {
				t.Fatalf("round %d: %s, sent beside the others, answered %d %s, want 200", round, name, response.Code, response.Body.String())
			}
		}
	}
}
