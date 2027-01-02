//go:build testhooks

package conversations_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

func TestCommentMentionExpectsReplyFollowsTheComment(t *testing.T) {
	t.Parallel()
	listener := envoytest.New(t, envoytest.Live("s1", "planner", "aside", "btw", "steer"))
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mention receipts", "before")
	mention := []map[string]any{{"target": "session:s1"}}
	sendOf := func(body string) (envoytest.Send, bool) {
		sends := listener.Sends()
		at := slices.IndexFunc(sends, func(send envoytest.Send) bool { return send.Text == body })
		if at < 0 {
			return envoytest.Send{}, false
		}
		return sends[at], true
	}
	post := func(body string, input map[string]any) string {
		t.Helper()
		input["body"], input["mentions"] = body, mention
		created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, input))
		if len(created.Deliveries) != 1 || created.Deliveries[0].State != "pending" {
			t.Fatalf("deliveries of %q = %#v, want one pending delivery", body, created.Deliveries)
		}
		apitest.WaitUntil(t, fmt.Sprintf("the mention send of %q to reach Envoy", body), func() bool {
			_, sent := sendOf(body)
			return sent
		})
		return created.ID
	}

	const plain = "The staging deploy is green."
	root := post(plain, map[string]any{})
	const threaded = "It was green here too."
	post(threaded, map[string]any{"reply_to": root})
	const underAsk = "Say more about the second option."
	post(underAsk, map[string]any{"ask_id": testserver.OpenTurnAsk(t, handler, issue.Key, "Which approach?")})
	const interrupting = "Stop the deploy."
	post(interrupting, map[string]any{"delivery": "btw"})

	for _, tc := range []struct {
		name string
		body string
		want contracts.ExpectsReply
	}{
		{name: "a plain comment wants nothing back", body: plain, want: contracts.ExpectsReplyUnset},
		{name: "a reply in a thread invites one", body: threaded, want: contracts.ExpectsReplyOptional},
		{name: "a comment under an ask invites one", body: underAsk, want: contracts.ExpectsReplyOptional},
		{name: "a btw waits on one", body: interrupting, want: contracts.ExpectsReplyRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, sent := sendOf(tc.body)
			if !sent {
				t.Fatalf("Envoy was sent no delivery of %q", tc.body)
			}
			if got.ExpectsReply != tc.want {
				t.Fatalf("expects_reply of %q = %q, want %q", tc.body, got.ExpectsReply, tc.want)
			}
		})
	}
}
