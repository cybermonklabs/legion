//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestASessionAnswersAnAttemptBeforeItsFirstTry: the attempt a post opens for session:S names no
// session until the relay tries it, and its committed intent names S. So S's answer is taken
// before that try, on an issue comment and on a direct post, and another session's is refused.
// The answer ends the attempt, and the relay then sends nothing for it.
//
// Production change that fails it: judge an answer by the attempt's recorded session alone, and S
// is refused; or send an attempt whose intent is still pending whatever the attempt's state, and
// the listener is given the answered post.
func TestASessionAnswersAnAttemptBeforeItsFirstTry(t *testing.T) {
	t.Parallel()
	target := "session:" + apitest.DirectSession
	for _, post := range []struct {
		name   string
		write  func(rig *testserver.DirectPostRig) *httptest.ResponseRecorder
		answer string
	}{
		{
			name: "an issue comment",
			write: func(rig *testserver.DirectPostRig) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{
					"body": apitest.DirectText("A question on the issue"), "mentions": []map[string]any{{"target": target}},
				}, "alice")
			},
			answer: "/reply",
		},
		{
			name: "a direct post",
			write: func(rig *testserver.DirectPostRig) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments", map[string]any{
					"body": apitest.DirectText("A question in the conversation"), "delivery": "steer",
				}, "alice")
			},
			answer: "/direct-replies",
		},
	} {
		t.Run(post.name, func(t *testing.T) {
			t.Parallel()
			modes := []string{"btw", "aside", "steer"}
			listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
				apitest.DirectSession:   {Title: "alpha", Capabilities: modes},
				apitest.StrangerSession: {Title: "beta", Capabilities: modes},
			}, nil)
			rig := &testserver.DirectPostRig{IntentRig: testserver.NewIntentRig(t, "REL", listener, nil, testserver.TestServerOptions{})}
			written := post.write(rig)
			if written.Code != http.StatusCreated {
				t.Fatalf("write %s: status=%d body=%s, want 201", post.name, written.Code, written.Body.String())
			}
			id := apitest.DecodeBody[model.Comment](t, written).ID
			attempt := func() model.CommentDelivery {
				t.Helper()
				read, err := conversationkit.LoadCommentDeliveryForTest(t.Context(), rig.Database.Pool, id, target, 1)
				if err != nil {
					t.Fatalf("read the attempt of %s: %v", post.name, err)
				}
				return read
			}
			if intents := testserver.IntentsOf(t, rig.Database, id); len(intents) != 1 || intents[0].State != model.IntentPending || intents[0].FirstTriedAt != nil {
				t.Fatalf("the intents of %s are %+v, want one the relay has not tried", post.name, intents)
			}
			if opened := attempt(); opened.State != model.DeliveryStatePending || opened.SessionID != nil {
				t.Fatalf("the attempt of %s is %+v, want it pending for no recorded session", post.name, opened)
			}
			answer := func(session string) *httptest.ResponseRecorder {
				return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+id+post.answer, map[string]any{
					"actor": apitest.SessionActorOf(session), "target": target, "attempt": 1, "body": "The answer of " + session,
				})
			}
			if refused := answer(apitest.StrangerSession); refused.Code != http.StatusForbidden {
				t.Errorf("another session's answer to %s: status=%d body=%s, want 403", post.name, refused.Code, refused.Body.String())
			}
			taken := answer(apitest.DirectSession)
			if taken.Code != http.StatusCreated {
				t.Fatalf("the session's answer to %s: status=%d body=%s, want 201", post.name, taken.Code, taken.Body.String())
			}
			reply := apitest.DecodeBody[model.Comment](t, taken)
			answered := attempt()
			if answered.State == model.DeliveryStatePending || answered.ReplyID == nil || *answered.ReplyID != reply.ID {
				t.Errorf("the answered attempt of %s is %+v, want it ended with the reply %s", post.name, answered, reply.ID)
			}
			if reply.ReplyTo == nil || *reply.ReplyTo != id || reply.Body != "The answer of "+apitest.DirectSession {
				t.Errorf("the stored answer is %+v, want the session's text under %s", reply, id)
			}
			mark := rig.Listened.Mark()
			testserver.AwaitIntentsSettled(t, rig.Database, id)
			for _, request := range rig.Listened.Since(mark) {
				if request.Path == "/v1/messages/send" {
					t.Errorf("the relay sent %s after the session had answered %s", request, post.name)
				}
			}
			if after := attempt(); after.State != answered.State || after.ReplyID == nil || *after.ReplyID != reply.ID {
				t.Errorf("the attempt of %s after the relay is %+v, want it as the answer left it, %+v", post.name, after, answered)
			}
		})
	}
}
