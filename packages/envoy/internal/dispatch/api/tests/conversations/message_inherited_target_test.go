//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestReplyEventsMarkOnlyInheritedTargets(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewMentionListener(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reply target inheritance", "before")
	const threadTarget = "session:s1"
	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "target": threadTarget, "delivery": "btw",
	}, "alice")

	checkEvent := func(t *testing.T, id, wantTarget, wantInherited string) {
		t.Helper()
		var target, recordedThreadTarget string
		var inherited []byte
		err := database.Pool.QueryRow(t.Context(), `
			select payload->>'target', payload->>'thread_target', payload->'inherited_target'
			from events
			where type = 'message.answered' and payload->>'id' = $1
		`, id).Scan(&target, &recordedThreadTarget, &inherited)
		if err != nil {
			t.Fatalf("read stored message.answered event for %s: %v", id, err)
		}
		if target != wantTarget || recordedThreadTarget != threadTarget {
			t.Fatalf("stored target = %q, thread_target = %q, want %q and %q", target, recordedThreadTarget, wantTarget, threadTarget)
		}
		if got := string(inherited); got != wantInherited {
			t.Fatalf("stored inherited_target = %q, want %q (empty means the key is absent)", got, wantInherited)
		}
	}

	for _, tc := range []struct {
		name          string
		input         map[string]any
		wantTarget    string
		wantInherited string
	}{
		{"explicitly different target", map[string]any{"target": "session:s2", "delivery": "steer", "inherit_target": true}, "session:s2", ""},
		{"explicitly matching target", map[string]any{"target": threadTarget, "delivery": "steer", "inherit_target": true}, threadTarget, "true"},
		{"matching target without opt-in", map[string]any{"target": threadTarget, "delivery": "steer"}, threadTarget, ""},
		{"implicit target", map[string]any{}, threadTarget, "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.input["body"] = "Here is an update."
			tc.input["in_reply_to"] = root.ID
			reply := apitest.CreateIssueMessage(t, handler, issue.Key, tc.input, "alice")
			checkEvent(t, reply.ID, tc.wantTarget, tc.wantInherited)
		})
	}

	t.Run("session answer to a targeted message", func(t *testing.T) {
		response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, ship it.",
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("answer the root: status=%d body=%s", response.Code, response.Body.String())
		}
		reply := apitest.DecodeBody[model.Message](t, response)
		checkEvent(t, reply.ID, threadTarget, "true")
	})
}
