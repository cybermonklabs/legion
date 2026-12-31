//go:build testhooks

package conversations_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestCommentBodyTargetOfNoRouteFormIsRefused(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Body target refusal", "before")

	array := apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "Please look.",
		"mentions": []map[string]any{{"target": "session:a.b"}},
	})
	if array.Code != http.StatusBadRequest ||
		!strings.Contains(array.Body.String(), `"code":"MENTION_INPUT"`) ||
		!strings.Contains(array.Body.String(), "mention target must be role:") {
		t.Fatalf("the array target session:a.b: status=%d body=%s", array.Code, array.Body.String())
	}

	for _, tc := range []struct {
		name  string
		input map[string]any
	}{
		{"an agent address no route reaches", map[string]any{"body": "[x](dispatch://agent/a.b) please look."}},
		{"the same address beside a delivery mode", map[string]any{
			"body": "[x](dispatch://agent/a.b) please look.", "delivery": "btw",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := apitest.PostMentionedComment(t, handler, issue.Key, tc.input)
			if response.Code != http.StatusBadRequest ||
				!strings.Contains(response.Body.String(), `"code":"MENTION_INPUT"`) ||
				!strings.Contains(response.Body.String(), "mention target must be role:") {
				t.Fatalf("%s: status=%d body=%s, want the array's 400 MENTION_INPUT and its reason",
					tc.name, response.Code, response.Body.String())
			}
		})
	}
	if rows := apitest.CountCommentRows(t, handler, issue.Key); rows != 0 {
		t.Fatalf("the refused writes left %d comments, want none", rows)
	}

	coded := map[string]any{"body": "The address is `dispatch://agent/a.b`, which names nobody."}
	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, coded))
	if created.Body != coded["body"] || len(created.Mentions) != 0 || len(created.Deliveries) != 0 {
		t.Fatalf("the address in a code span = %q / %#v / %#v, want it stored as written, naming nobody",
			created.Body, created.Mentions, created.Deliveries)
	}
	if len(sends()) != 0 {
		t.Fatalf("sends = %#v, want none", sends())
	}
}
