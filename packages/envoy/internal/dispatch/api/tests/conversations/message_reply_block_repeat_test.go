//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestARepeatOfAKeyedMessageReplyAnswersItsBlockAgain(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := testserver.CreateTestIssue(t, handler, "KEYB", "Keyed replies that name a block")

	t.Run("an issue message", func(t *testing.T) {
		root := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "One.\n\nTwo."}, "alice")
		two := &model.ReplyBlock{
			Node:    "message/" + root.ID + "#b2",
			Ref:     "dispatch://" + issue + "/message/" + root.ID + "#b-b2",
			BlockID: "b2",
			Text:    "Two.",
		}
		input := map[string]any{"body": "On two.", "in_reply_to": root.ID, "in_reply_to_block": "b2"}
		path := "/api/v2/issues/" + issue + "/messages"
		first := apitest.KeyedRequest(t, handler, http.MethodPost, path, input, "bob", "issue-reply-1")
		if first.Code != http.StatusCreated || apitest.Replayed(first) {
			t.Fatalf("the first press: status=%d replayed=%v body=%s", first.Code, apitest.Replayed(first), first.Body.String())
		}
		apitest.RequireReplyBlock(t, "the first press", apitest.DecodeBody[model.Message](t, first).ReplyBlock, two)

		again := apitest.KeyedRequest(t, handler, http.MethodPost, path, input, "bob", "issue-reply-1")
		if again.Code != http.StatusCreated || !apitest.Replayed(again) {
			t.Fatalf("the repeat: status=%d replayed=%v body=%s", again.Code, apitest.Replayed(again), again.Body.String())
		}
		apitest.RequireReplyBlock(t, "the repeat", apitest.DecodeBody[model.Message](t, again).ReplyBlock, two)
	})

	t.Run("a single-session send", func(t *testing.T) {
		direct := apitest.DecodeBody[model.Message](t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{
			"body": "Direct one.\n\nDirect two.", "delivery": "btw",
		}, "alice"))
		two := &model.ReplyBlock{Node: "message/" + direct.ID + "#b2", BlockID: "b2", Text: "Direct two."}
		input := map[string]any{
			"body": "On direct two.", "delivery": "btw", "in_reply_to": direct.ID, "in_reply_to_block": "b2",
		}
		first := apitest.PostAgentMessageKeyed(t, handler, "s1", input, "alice", "agent-reply-1")
		if first.Code != http.StatusCreated || apitest.Replayed(first) {
			t.Fatalf("the first press: status=%d replayed=%v body=%s", first.Code, apitest.Replayed(first), first.Body.String())
		}
		apitest.RequireReplyBlock(t, "the first press", apitest.DecodeBody[model.Message](t, first).ReplyBlock, two)

		again := apitest.PostAgentMessageKeyed(t, handler, "s1", input, "alice", "agent-reply-1")
		if again.Code != http.StatusCreated || !apitest.Replayed(again) {
			t.Fatalf("the repeat: status=%d replayed=%v body=%s", again.Code, apitest.Replayed(again), again.Body.String())
		}
		apitest.RequireReplyBlock(t, "the repeat", apitest.DecodeBody[model.Message](t, again).ReplyBlock, two)
	})
}
