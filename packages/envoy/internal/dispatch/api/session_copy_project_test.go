package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func requireSentProject(t *testing.T, sent []map[string]any, form subjectnames.SessionCopyForm, want string) {
	t.Helper()
	if len(sent) != 1 {
		t.Fatalf("the listener took %v, want one send", sent)
	}
	project, named := sent[0]["project"]
	if form && project != want {
		t.Errorf("the send names the project %v, want %s", project, want)
	}
	if named && !bool(form) {
		t.Errorf("the send names the project %v, want no project while the form is off", project)
	}
}

func TestEachPostForASessionIsSentWithTheProjectOfItsEvent(t *testing.T) {
	t.Parallel()
	const mention = "[planner](dispatch://agent/s1) please look."
	comment := func(path func(t *testing.T, handler http.Handler) string) func(*testing.T, http.Handler) string {
		return func(t *testing.T, handler http.Handler) string {
			t.Helper()
			response := dispatchRequest(t, handler, http.MethodPost, path(t, handler), map[string]any{"body": mention}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("comment: status=%d body=%s", response.Code, response.Body.String())
			}
			return decodeBody[model.Comment](t, response).ID
		}
	}
	for i, tc := range []struct {
		name, want string
		post       func(t *testing.T, handler http.Handler) (id string)
		onMessage  bool
	}{
		{name: "a mention in a comment on an issue", want: "TEST", post: comment(func(t *testing.T, handler http.Handler) string {
			return "/api/v1/issues/" + createInteractionIssue(t, handler, "TEST", "A mention", "before").Key + "/comments"
		})},
		{name: "a mention in a comment on a project's document", want: "CORE", post: comment(func(t *testing.T, handler http.Handler) string {
			if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "CORE", "name": "Core"}, "alice"); response.Code != http.StatusCreated {
				t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
			}
			return "/api/v1/artifacts/" + createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n").ID + "/comments"
		})},
		{name: "a message on an issue", want: "TEST", onMessage: true, post: func(t *testing.T, handler http.Handler) string {
			issue := createInteractionIssue(t, handler, "TEST", "A message", "before")
			return requireCreatedMessage(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
				"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
			}, "alice")).ID
		}},
		{name: "a direct message", want: "_", onMessage: true, post: func(t *testing.T, handler http.Handler) string {
			return requireCreatedMessage(t, postAgentMessage(t, handler, "s1", map[string]any{"body": "Can this ship?", "delivery": "steer"}, "alice")).ID
		}},
	} {
		forms := []subjectnames.SessionCopyForm{true}
		if i == 0 {
			forms = []subjectnames.SessionCopyForm{false, true}
		}
		for _, form := range forms {
			t.Run(fmt.Sprintf("%s, the form %t", tc.name, form), func(t *testing.T) {
				t.Parallel()
				listener, sends := partyListener(t)
				testcleanup.Add(t, listener.Close)
				handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, relay: true, sessionCopyForm: form})
				id := tc.post(t, handler)
				if tc.onMessage {
					if attempt := settledMessageDelivery(t, database, id, 1); attempt.State != model.DeliveryStateSent {
						t.Fatalf("the message's attempt settled %#v, want it sent", attempt)
					}
				} else if attempts := settledCommentDeliveries(t, database, id); len(attempts) != 1 || attempts[0].State != model.DeliveryStateSent {
					t.Fatalf("the mention's attempts settled %#v, want one sent", attempts)
				}
				requireSentProject(t, sends(), form, tc.want)
			})
		}
	}
}

func TestADefinitionsQuestionIsSentForNoProject(t *testing.T) {
	t.Parallel()
	for _, form := range []subjectnames.SessionCopyForm{false, true} {
		t.Run(fmt.Sprintf("the form %t", form), func(t *testing.T) {
			t.Parallel()
			listener, sends := partyListener(t)
			testcleanup.Add(t, listener.Close)
			s := &server{deps: Deps{
				Envoy: envoy.New(listener.URL, envoy.WithSessionCopyForm(form), envoy.WithAccountTokenFile(testEnvoyAccountTokenFile(t, listener.URL))),
			}}
			if err := s.sendSystemFrame(context.Background(), sideQuestionFrame("q1", "s1", "What does the word mean here?")); err != nil {
				t.Fatalf("send the question: %v", err)
			}
			requireSentProject(t, sends(), form, "_")
		})
	}
}

func TestAQueuedMessageIsStoredWhereTheSwitchPlacesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		post          func(t *testing.T, handler http.Handler) model.Message
	}{
		{"a message on an issue", "TEST", func(t *testing.T, handler http.Handler) model.Message {
			issue := createInteractionIssue(t, handler, "TEST", "A message", "before")
			return requireCreatedMessage(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
				"body": "Can this ship?", "target": "session:ghost", "delivery": "steer",
			}, "alice"))
		}},
		{"a direct message", "_", func(t *testing.T, handler http.Handler) model.Message {
			return requireCreatedMessage(t, postAgentMessage(t, handler, "ghost", map[string]any{"body": "Can this ship?", "delivery": "steer"}, "alice"))
		}},
	} {
		for _, form := range []subjectnames.SessionCopyForm{false, true} {
			t.Run(fmt.Sprintf("%s, the form %t", tc.name, form), func(t *testing.T) {
				t.Parallel()
				recorder := NewAgentPublishRecorder()
				handler, database, _ := newTakeOverWindowServer(t, testServerOptions{
					envoyURL: stoppedAndLive(t).url, relay: true, agentPublisher: recorder, sessionCopyForm: form,
				})
				message := tc.post(t, handler)
				if attempt := queuedAttempt(t, database, message.ID); attempt.State != model.DeliveryStateQueued {
					t.Fatalf("the message's attempt settled %#v, want it queued", attempt)
				}
				const agent = "notifications.agent.ghost"
				subject, topic := agent, agent
				if form {
					subject, topic = "notifications.dispatch.agent."+tc.project+".ghost", "notifications.agent."+tc.project+".ghost"
				}
				stored := recorder.stored()
				if len(stored) != 1 || stored[0].subject != subject || stored[0].envelope.Topic != topic {
					t.Fatalf("the queue holds %+v, want one copy on %s with topic %s", stored, subject, topic)
				}
				if want := stored[0].envelope.DedupeKey + ":" + agent; stored[0].msgID != want {
					t.Errorf("the copy's message id is %q, want %q, the one of its agent subject", stored[0].msgID, want)
				}
			})
		}
	}
}
