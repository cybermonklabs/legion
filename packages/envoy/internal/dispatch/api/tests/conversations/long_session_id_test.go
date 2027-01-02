//go:build testhooks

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
// send to answers an id one byte past store.MaxSessionIDBytes with 400 and the bound, and stores
// nothing. A post to an id at the bound is taken, and so is an edit of a post that mentions a longer
// one already.
func TestAWriteToASessionIDLongerThanAnyIsRefusedBeforeItIsStored(t *testing.T) {
	t.Parallel()
	live, sent := true, []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Long session ids", "before")
	longest, tooLong := strings.Repeat("a", store.MaxSessionIDBytes), strings.Repeat("a", store.MaxSessionIDBytes+1)
	refusal := fmt.Sprintf("a session id has at most %d bytes, and this one has %d", store.MaxSessionIDBytes, len(tooLong))
	post := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "hi", "delivery": "btw", "mentions": []map[string]any{{"target": "session:" + longest}},
	}, "alice"))
	stored := func(t *testing.T) (state string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select format('%s posts, %s edited, %s mentions',
			(select count(*) from comments), (select count(*) from comments where edited_at is not null),
			(select count(*) from comment_mentions))`).Scan(&state); err != nil {
			t.Fatalf("count the posts: %v", err)
		}
		return state + ", settings " + apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/settings/new-issue", nil, "alice").Body.String()
	}
	for _, row := range []struct {
		name, method, route, code string
		input                     map[string]any
	}{
		{"a mention of an issue's comment", http.MethodPost, "/api/v2/issues/" + issue.Key + "/comments", "MENTION_INPUT",
			map[string]any{"body": "hi", "delivery": "btw", "mentions": []map[string]any{{"target": "session:" + tooLong}}}},
		{"a mention in the body", http.MethodPost, "/api/v2/issues/" + issue.Key + "/comments", "MENTION_INPUT",
			map[string]any{"body": "[a](dispatch://agent/" + tooLong + ") please look."}},
		{"a mention in an edited body", http.MethodPatch, "/api/v2/comments/" + post, "MENTION_INPUT",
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
		{"the session of new issues", http.MethodPut, "/api/v2/settings/new-issue", "INVALID_BODY",
			map[string]any{"label": "", "session": tooLong}},
		{"the session of new issues, in the settings", http.MethodPatch, "/api/v2/settings", "INVALID_INPUT",
			map[string]any{"new_issue": map[string]any{"label": "", "session": tooLong}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := stored(t)
			apitest.RequireRefusal(t, row.name, apitest.DispatchRequest(t, handler, row.method, row.route, row.input, "alice"), row.code, refusal)
			if after := stored(t); after != before {
				t.Errorf("the refusal left %s, want %s as before it", after, before)
			}
		})
	}
	older := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": "hi"}, "alice"))
	apitest.SeedExec(t, database, "a mention from before the bound",
		`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, older, "session:"+tooLong)
	edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+older,
		map[string]any{"body": "[a](dispatch://agent/" + tooLong + ") please look again."}, "alice")
	if edited.Code != http.StatusOK {
		t.Errorf("an edit that keeps a stored mention: status=%d body=%s, want 200", edited.Code, edited.Body.String())
	}
}
