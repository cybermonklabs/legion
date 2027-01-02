//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireSentProject(t *testing.T, sent []envoytest.Send, want string) {
	t.Helper()
	if len(sent) != 1 {
		t.Fatalf("Envoy took %v, want one send", sent)
	}
	if subject := "notifications.dispatch.agent." + want + ".s1"; sent[0].Subject != subject {
		t.Errorf("the copy is on %s, want %s", sent[0].Subject, subject)
	}
}

func TestEachPostForASessionIsSentWithTheProjectOfItsEvent(t *testing.T) {
	t.Parallel()
	const mention = "[planner](dispatch://agent/s1) please look."
	comment := func(path func(t *testing.T, handler http.Handler) string) func(*testing.T, http.Handler) string {
		return func(t *testing.T, handler http.Handler) string {
			t.Helper()
			response := apitest.DispatchRequest(t, handler, http.MethodPost, path(t, handler), map[string]any{"body": mention}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("comment: status=%d body=%s", response.Code, response.Body.String())
			}
			return apitest.DecodeBody[model.Comment](t, response).ID
		}
	}
	for _, tc := range []struct {
		name, want string
		post       func(t *testing.T, handler http.Handler) (id string)
		onMessage  bool
	}{
		{name: "a mention in a comment on an issue", want: "TEST", post: comment(func(t *testing.T, handler http.Handler) string {
			return "/api/v2/issues/" + apitest.CreateInteractionIssue(t, handler, "TEST", "A mention", "before").Key + "/comments"
		})},
		{name: "a mention in a comment on a project's document", want: "CORE", post: comment(func(t *testing.T, handler http.Handler) string {
			if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "CORE", "name": "Core"}, "alice"); response.Code != http.StatusCreated {
				t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
			}
			return "/api/v1/artifacts/" + testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n").ID + "/comments"
		})},
		{name: "a message on an issue", want: "TEST", onMessage: true, post: func(t *testing.T, handler http.Handler) string {
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A message", "before")
			return requireCreatedMessage(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
				"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
			}, "alice")).ID
		}},
		{name: "a direct message", want: "_", onMessage: true, post: func(t *testing.T, handler http.Handler) string {
			return requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Can this ship?", "delivery": "steer"}, "alice")).ID
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.PartyListener(t)
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
			id := tc.post(t, handler)
			if tc.onMessage {
				if attempt := testserver.SettledMessageDelivery(t, database, id, 1); attempt.State != model.DeliveryStateSent {
					t.Fatalf("the message's attempt settled %#v, want it sent", attempt)
				}
			} else if attempts := testserver.SettledCommentDeliveries(t, database, id); len(attempts) != 1 || attempts[0].State != model.DeliveryStateSent {
				t.Fatalf("the mention's attempts settled %#v, want one sent", attempts)
			}
			requireSentProject(t, listener.Sends(), tc.want)
		})
	}
}

// TestEachAttemptGoesOutUnderItsOwnKeyWithItsProjectAndItsSmallCopy retries a post whose every whole
// copy Envoy refuses for its size.
func TestEachAttemptGoesOutUnderItsOwnKeyWithItsProjectAndItsSmallCopy(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 2*model.StandInFieldBytes)
	for _, tc := range []struct {
		name, retryMode string
		keys            func(id string) [2]string
		post            func(t *testing.T, handler http.Handler, issue string) (id, retries string)
		state           func(t *testing.T, database *store.Store, id string, attempt int) string
	}{
		{name: "a mention", retryMode: "steer", keys: func(id string) [2]string {
			return [2]string{id + ":session:s1:steer", id + ":session:s1:steer:2"}
		}, post: func(t *testing.T, handler http.Handler, issue string) (string, string) {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
				"body": "[planner](dispatch://agent/s1) " + long,
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("comment: status=%d body=%s", response.Code, response.Body.String())
			}
			id := apitest.DecodeBody[model.Comment](t, response).ID
			return id, "/api/v2/comments/" + id + "/deliveries"
		}, state: func(t *testing.T, database *store.Store, id string, attempt int) string {
			attempts := testserver.SettledCommentDeliveries(t, database, id)
			if len(attempts) != attempt {
				t.Fatalf("the mention's attempts settled %#v, want %d", attempts, attempt)
			}
			return attempts[attempt-1].State
		}},
		{name: "a message", retryMode: "aside", keys: func(id string) [2]string {
			return [2]string{id + ":session:s1:steer", id + ":session:s1:steer:2"}
		}, post: func(t *testing.T, handler http.Handler, issue string) (string, string) {
			id := requireCreatedMessage(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/messages", map[string]any{
				"body": long, "target": "session:s1", "delivery": "steer",
			}, "alice")).ID
			return id, "/api/v2/messages/" + id + "/deliveries"
		}, state: func(t *testing.T, database *store.Store, id string, attempt int) string {
			return testserver.SettledMessageDelivery(t, database, id, attempt).State
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			posts := make(chan envoytest.Send, 8)
			listener := envoytest.New(t, envoytest.Live("s1", "planner", "aside", "btw", "steer"))
			listener.Before(func(_ context.Context, call envoytest.Call) error {
				if call.Ask != envoytest.AskResolve {
					return nil
				}
				posts <- *call.Send
				if !strings.Contains(call.Send.Payload, `"payload_omitted":true`) {
					return envoytest.BadRequest("the message is too large")
				}
				return nil
			})
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
			id, retries := tc.post(t, handler, apitest.CreateInteractionIssue(t, handler, "TEST", "A retry", "before").Key)
			for attempt, key := range tc.keys(id) {
				if attempt > 0 {
					if retry := apitest.DispatchRequest(t, handler, http.MethodPost, retries, map[string]any{"delivery": tc.retryMode}, "alice"); retry.Code != http.StatusCreated {
						t.Fatalf("retry: status=%d body=%s", retry.Code, retry.Body.String())
					}
				}
				whole := testwait.Receive(t, "the attempt's whole copy", posts)
				small := testwait.Receive(t, "the attempt's small copy", posts)
				for _, sent := range []envoytest.Send{whole, small} {
					if sent.Key != key || sent.Subject != "notifications.dispatch.agent.TEST.s1" {
						t.Errorf("a copy of attempt %d went out under the key %q on %s, want %q on the subject of TEST", attempt+1, sent.Key, sent.Subject, key)
					}
				}
				if small.Payload != model.StandInFrame(whole.Payload) {
					t.Errorf("the small copy of attempt %d is %s, want the whole one with its payload left out", attempt+1, small.Payload)
				}
				if frame := decodeDeliveryFrame(t, small.Payload); frame.Delivery.Attempt != attempt+1 {
					t.Errorf("the copy of attempt %d says that it is attempt %d", attempt+1, frame.Delivery.Attempt)
				}
				if state := tc.state(t, database, id, attempt+1); state != model.DeliveryStateSent {
					t.Errorf("attempt %d settled %s, want it sent", attempt+1, state)
				}
			}
			if len(posts) != 0 {
				t.Errorf("Envoy was asked of %d sends more than the two of each attempt", len(posts))
			}
		})
	}
}

func TestADefinitionsQuestionIsSentForItsProject(t *testing.T) {
	t.Parallel()
	listener := apitest.PartyListener(t)
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: listener.Direct()}})
	if err := graphkit.ServerSendSystemFrameForTest(s.Server, context.Background(), graphkit.SideQuestionFrameForTest("q1", "s1", "What does the word mean here?", "TEST")); err != nil {
		t.Fatalf("send the question: %v", err)
	}
	requireSentProject(t, listener.Sends(), "TEST")
}

func TestAQueuedMessageIsStoredWhereTheSwitchPlacesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		post          func(t *testing.T, handler http.Handler) model.Message
	}{
		{"a message on an issue", "TEST", func(t *testing.T, handler http.Handler) model.Message {
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A message", "before")
			return requireCreatedMessage(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
				"body": "Can this ship?", "target": "session:ghost", "delivery": "steer",
			}, "alice"))
		}},
		{"a direct message", "_", func(t *testing.T, handler http.Handler) model.Message {
			return requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "ghost", map[string]any{"body": "Can this ship?", "delivery": "steer"}, "alice"))
		}},
	} {
		for _, form := range []subjectnames.SessionCopyForm{false, true} {
			t.Run(fmt.Sprintf("%s, the form %t", tc.name, form), func(t *testing.T) {
				t.Parallel()
				recorder := conversations.NewAgentPublishRecorder()
				handler, database, _ := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{
					EnvoyURL: apitest.StoppedAndLive(t).URL, Relay: true, AgentPublisher: recorder, SessionCopyForm: form,
				})
				message := tc.post(t, handler)
				if attempt := testserver.QueuedAttempt(t, database, message.ID); attempt.State != model.DeliveryStateQueued {
					t.Fatalf("the message's attempt settled %#v, want it queued", attempt)
				}
				const agent = "notifications.agent.ghost"
				subject, topic := agent, agent
				if form {
					subject, topic = "notifications.dispatch.agent."+tc.project+".ghost", "notifications.agent."+tc.project+".ghost"
				}
				if retry := apitest.RetryDelivery(t, handler, message.ID, "aside", "alice"); retry.Code != http.StatusCreated {
					t.Fatalf("retry in another mode: status=%d body=%s", retry.Code, retry.Body.String())
				}
				if attempt := testserver.SettledMessageDelivery(t, database, message.ID, 2); attempt.State != model.DeliveryStateQueued {
					t.Fatalf("the Retry's attempt settled %#v, want it queued", attempt)
				}
				stored := conversations.AgentPublishRecorderStoredForTest(recorder)
				if len(stored) != 2 {
					t.Fatalf("the queue holds %+v, want one copy of each attempt", stored)
				}
				for index, sent := range []string{"steer", "steer:2"} {
					held := stored[index]
					if held.Subject != subject || held.Envelope.Topic != topic {
						t.Errorf("attempt %d's copy is on %s with topic %s, want %s with topic %s", index+1, held.Subject, held.Envelope.Topic, subject, topic)
					}
					if want := contracts.AgentSendDedupeKey("ghost", message.ID+":session:ghost:"+sent) + ":" + agent; held.MsgID != want {
						t.Errorf("attempt %d's message id is %q, want %q, the one of its agent subject", index+1, held.MsgID, want)
					}
				}
			})
		}
	}
}
