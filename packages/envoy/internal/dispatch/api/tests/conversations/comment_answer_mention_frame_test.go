//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A comment the answer route wrote has no comment.created. A Retry of a mention that an edit
// added to it opens its attempt on the event of the first one, and the session is handed the
// frame that a comment of the create route in the same thread gives it: a comment.created with
// the thread, its ask's question, state, turn and sessions, and the document's name, slug and project.
func TestARetryOfAMentionAddedToAnAnswerFramesTheComment(t *testing.T) {
	t.Parallel()
	handler, database, frameOf := newFrameServer(t)
	apitest.CreateTestProject(t, handler, "OWN")

	for name, row := range map[string]struct {
		project  string
		reopened bool
	}{
		"in an ask's thread on an issue":                    {project: "TASK"},
		"in the thread of an ask reopened since the answer": {project: "AGAIN", reopened: true},
		"on a project's document":                           {project: "OWN"},
	} {
		t.Run(name, func(t *testing.T) {
			project := row.project
			var comments string
			thread := map[string]any{}
			if project == "OWN" {
				comments = "/api/v1/artifacts/" + testserver.CreateProjectDocument(t, handler, project, "Runbook", "# Runbook\n\nStep one.\n").ID + "/comments"
			} else {
				issue := "/api/v1/issues/" + testserver.CreateTestIssue(t, handler, project, "Steps")
				comments = issue + "/comments"
				asked := apitest.DispatchRequest(t, handler, http.MethodPost, issue+"/asks", map[string]any{"question": "Is step one right?"}, "alice")
				if asked.Code != http.StatusCreated {
					t.Fatalf("open the ask: status=%d body=%s", asked.Code, asked.Body.String())
				}
				thread["ask_id"] = apitest.DecodeBody[model.Ask](t, asked).ID
			}
			post := func(body, target string) apitest.MentionedCommentRead {
				input := map[string]any{"body": body, "mentions": []map[string]any{{"target": "session:" + target}}}
				for member, value := range thread {
					input[member] = value
				}
				return apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, handler, http.MethodPost, comments, input, "alice"))
			}
			question := post("Is step one right?", "s2")
			testserver.SettledCommentDeliveries(t, database, question.ID)
			replied := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+question.ID+"/replies", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s2"}, "attempt": 1, "body": "Step one is right.",
			})
			if replied.Code != http.StatusCreated {
				t.Fatalf("answer the mention: status=%d body=%s", replied.Code, replied.Body.String())
			}
			answer := apitest.DecodeBody[model.Comment](t, replied).ID
			body := "Step one is right. [planner](dispatch://agent/s1) wrote it."
			edited := apitest.BearerRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+answer,
				map[string]any{"actor": map[string]any{"kind": "session", "id": "s2"}, "body": body})
			if edited.Code != http.StatusOK {
				t.Fatalf("edit the answer: status=%d body=%s", edited.Code, edited.Body.String())
			}
			if row.reopened {
				if _, err := database.Pool.Exec(t.Context(), `update comments set turn = null where id = $1`, answer); err != nil {
					t.Fatalf("leave the answer with no turn, as one written while its ask was closed: %v", err)
				}
			}
			for _, statement := range []string{
				`update comment_deliveries set state = 'failed', error = 'not sent', claimed_at = null where comment_id = $1 and state = 'pending'`,
				`update delivery_intents set state = 'failed', settled_at = now() where post_id = $1 and state = 'pending'`,
			} {
				if _, err := database.Pool.Exec(t.Context(), statement, answer); err != nil {
					t.Fatalf("end the added mention's first attempt: %v", err)
				}
			}

			retried := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+answer+"/deliveries",
				map[string]any{"delivery": "steer"}, "alice")
			if retried.Code != http.StatusCreated {
				t.Fatalf("retry the added mention: status=%d body=%s, want 201", retried.Code, retried.Body.String())
			}
			testserver.SettledCommentDeliveries(t, database, answer)

			var first, second *int64
			if err := database.Pool.QueryRow(t.Context(), `
				select (select event_id from delivery_intents where post_id = $1 and attempt = 1),
				       (select event_id from delivery_intents where post_id = $1 and attempt = 2)
			`, answer).Scan(&first, &second); err != nil {
				t.Fatalf("read the events of both attempts: %v", err)
			}
			if first == nil || second == nil || *first != *second {
				t.Errorf("the Retry's intent names event %v, want the edit's %v that the first attempt names", second, first)
			}

			reference := post("Thank you.", "s1")
			testserver.SettledCommentDeliveries(t, database, reference.ID)
			got, want := frameOf(t, answer, 2).Event, frameOf(t, reference.ID, 1).Event
			if got.Type != "comment.created" || got.Actor.ID != "s2" || got.Project != project ||
				core.DerefForTest(got.IssueKey) != core.DerefForTest(want.IssueKey) || core.DerefForTest(got.ArtifactID) != core.DerefForTest(want.ArtifactID) {
				t.Errorf("the frame carries a %s event by %+v of project %q, issue %q, document %q; want the comment.created by s2 of project %s, issue %q, document %q",
					got.Type, got.Actor, got.Project, core.DerefForTest(got.IssueKey), core.DerefForTest(got.ArtifactID), project, core.DerefForTest(want.IssueKey), core.DerefForTest(want.ArtifactID))
			}
			comment := got.Payload
			if comment.ID != answer || comment.Body != body || len(comment.Mentions) != 1 || comment.Mentions[0].Target != "session:s1" {
				t.Errorf("the frame's comment is %+v, want the edited answer with its mention", comment.Comment)
			}
			if len(comment.Deliveries) != 0 || len(want.Payload.Deliveries) != 0 {
				t.Errorf("the frame carries %d attempts and the create route's %d, want none in both: an attempt's error text has no small bound",
					len(comment.Deliveries), len(want.Payload.Deliveries))
			}
			askID, _ := thread["ask_id"].(string)
			root := question.ID
			if askID != "" {
				root = ""
			}
			if comment.ThreadRootID != root || core.DerefForTest(comment.ReplyTo) != root || core.DerefForTest(comment.AskID) != askID {
				t.Errorf("the frame puts the comment in the thread of comment %q (reply_to %q), ask %q; want comment %q, ask %q",
					comment.ThreadRootID, core.DerefForTest(comment.ReplyTo), core.DerefForTest(comment.AskID), root, askID)
			}
			waitingOn := ""
			if askID != "" && !row.reopened {
				waitingOn = "human"
			}
			if comment.AskWaitingOn != waitingOn {
				t.Errorf("the frame says that the ask waits on %q, want %q after a session's answer", comment.AskWaitingOn, waitingOn)
			}
			type place struct{ name, slug, project, question, state, sessions string }
			placed := func(payload model.CommentEventPayload) place {
				return place{payload.ArtifactName, payload.ArtifactSlug, payload.ProjectKey,
					payload.AskQuestion, payload.AskState, strings.Join(payload.AskSessions, " ")}
			}
			if askID != "" && placed(want.Payload).sessions != "s2" {
				t.Fatalf("the create route's frame names the ask's sessions %q, want s2, which answered in its thread", placed(want.Payload).sessions)
			}
			if placed(comment) != placed(want.Payload) {
				t.Errorf("the frame places the comment at %+v, want %+v as the create route's frame does", placed(comment), placed(want.Payload))
			}
		})
	}
}

// The frame of a mention is the comment's own event. A server that cannot read the stored payload
// of that event builds it from the comment, so a Retry hands the session the frame that the first
// attempt did, without thread_logins, which no topic carries either (outbox.topicPayload).
func TestAMentionWhoseEventCannotBeReadIsFramedFromTheComment(t *testing.T) {
	t.Parallel()
	handler, database, frameOf := newFrameServer(t)
	issue := "/api/v1/issues/" + testserver.CreateTestIssue(t, handler, "TASK", "Steps")
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, issue+"/asks", map[string]any{"question": "Is step one right?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("open the ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	comment := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, handler, http.MethodPost, issue+"/comments", map[string]any{
		"body": "Step one is right.", "ask_id": apitest.DecodeBody[model.Ask](t, asked).ID,
		"mentions": []map[string]any{{"target": "session:s1"}},
	}, "alice")).ID
	testserver.SettledCommentDeliveries(t, database, comment)
	for _, statement := range []string{
		`update events set payload = payload || '{"future":1e400}' where type = 'comment.created' and payload ->> 'id' = $1`,
		`update comment_deliveries set state = 'failed', error = 'not sent' where comment_id::text = $1`,
		`update delivery_intents set state = 'failed' where post_id::text = $1`,
	} {
		if tag, err := database.Pool.Exec(t.Context(), statement, comment); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows, %v", statement, tag.RowsAffected(), err)
		}
	}

	retried := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retried.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s, want 201", retried.Code, retried.Body.String())
	}
	testserver.SettledCommentDeliveries(t, database, comment)
	got, want := frameOf(t, comment, 2).Event, frameOf(t, comment, 1).Event
	want.Payload.ThreadLogins = nil
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the Retry's frame carries the event %+v, want the first attempt's %+v", got, want)
	}
}

func newFrameServer(t *testing.T) (http.Handler, *store.Store, func(t *testing.T, comment string, attempt int) mentionFrame) {
	t.Helper()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]},{"session_id":"s2","title":"tester","capabilities":["steer"]}]`
	var mu sync.Mutex
	var frames []mentionFrame
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/v1/registry/s1" || r.URL.Path == "/v1/registry/s2"):
			apitest.WriteSessionRecord(t, w, sessions, path.Base(r.URL.Path))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
				Session string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode mention send: %v", err)
			}
			if !contracts.DispatchPayloadIsEvent([]byte(request.Payload)) {
				t.Errorf("the listener and its clients take no event from the frame %s", request.Payload)
			}
			var frame mentionFrame
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Errorf("decode mention delivery frame %s: %v", request.Payload, err)
			}
			mu.Lock()
			frames = append(frames, frame)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"event_id": "envelope", "recipient": request.Session})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	return handler, database, func(t *testing.T, comment string, attempt int) mentionFrame {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		index := slices.IndexFunc(frames, func(frame mentionFrame) bool {
			return frame.Delivery.CommentID == comment && frame.Delivery.Attempt == attempt
		})
		if index < 0 {
			t.Fatalf("the listener took no frame of attempt %d of comment %s", attempt, comment)
		}
		return frames[index]
	}
}
