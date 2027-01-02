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

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

func TestTheMarksListKeepsThePinnedAndTheUnreadOnes(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issues := []string{
		apitest.CreateInteractionIssue(t, handler, "MARK", "Pinned", "A spec").Key,
		apitest.CreateInteractionIssue(t, handler, "READ", "Only read", "A spec").Key,
	}
	apitest.AgentThread(t, handler, "btw", "Which way?", "This way.")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for target, mark := range map[string]map[string]any{
		"agent/session-pinned":  {"pinned": true},
		"agent/session-read":    {"read_through": now},
		"agent/session-cleared": {"cleared_before": now},
		"issue/" + issues[0]:    {"pinned": true},
		"issue/" + issues[1]:    {"last_read_seq": 1},
	} {
		apitest.RequireTaken(t, "mark "+target, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/"+target, mark, "alice"), http.StatusOK)
	}
	for query, want := range map[string]struct {
		total int
		ids   []string
	}{
		"kind=agent":                           {4, []string{"s1", "session-cleared", "session-pinned", "session-read"}},
		"kind=agent&has=pinned,unread_replies": {2, []string{"s1", "session-pinned"}},
		"kind=agent&has=pinned,unread_replies&limit=1&offset=1":    {2, []string{"session-pinned"}},
		"kind=agent&has=pinned":                                    {1, []string{"session-pinned"}},
		"kind=agent&has=unread_replies":                            {1, []string{"s1"}},
		"kind=agent&has=pinned,unread_replies&ids=s1,session-read": {1, []string{"s1"}},
		"kind=artifact&ids=no-artifact":                            {0, []string{}},
		"kind=answer&ids=first":                                    {0, []string{}},
		"kind=thread&ids=":                                         {0, []string{}},
		"has=pinned":                                               {2, []string{issues[0], "session-pinned"}},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?"+query, nil, "alice")
		apitest.RequireTaken(t, "alice's marks under "+query, response, http.StatusOK)
		page := apitest.DecodeBody[struct {
			Items []struct{ ID string }
			Total int
		}](t, response)
		ids := []string{}
		for _, mark := range page.Items {
			ids = append(ids, mark.ID)
		}
		if !slices.Equal(ids, want.ids) || page.Total != want.total {
			t.Errorf("alice's marks under %s: %v of %d, want %v of %d", query, ids, page.Total, want.ids, want.total)
		}
	}
	for _, query := range []string{"has=dismissed", "has=", "has=pinned,read_through"} {
		t.Run("alice's marks under "+query, func(t *testing.T) {
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?"+query, nil, "alice"), http.StatusBadRequest, "INVALID_QUERY", "has")
		})
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?kind=agent&id=s1", nil, "alice"), http.StatusBadRequest, "QUERY_KEY_UNKNOWN", `"id"`)
}
