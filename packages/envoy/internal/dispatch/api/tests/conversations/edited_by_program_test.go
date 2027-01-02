//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A program can edit a person's post with that person's login. The agent that then gets the post reads the
// program's words, so its frame names the program; a post that the person edited names the person.
// An older build tells of a message's edit by message.edited alone, so the frame names that editor too.
func TestTheFrameOfAnEditedPostNamesWhoWroteItsWords(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edited posts", "before")
	program := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson)
	edit := func(t *testing.T, path, body string, byProgram bool) {
		t.Helper()
		input := map[string]any{"body": body}
		var answer *httptest.ResponseRecorder
		if byProgram {
			answer = apitest.AgentRequest(t, handler, http.MethodPatch, path, input, program)
		} else {
			answer = apitest.DispatchRequest(t, handler, http.MethodPatch, path, input, "alice")
		}
		if answer.Code != http.StatusOK {
			t.Fatalf("edit %s: status=%d body=%s", path, answer.Code, answer.Body)
		}
	}
	type post struct {
		Actor   model.Actor `json:"actor"`
		Payload struct {
			ID     string      `json:"id"`
			Body   string      `json:"body"`
			Author model.Actor `json:"author"`
		} `json:"payload"`
	}
	last := func(t *testing.T, id string) post {
		t.Helper()
		var found post
		for _, sent := range sends() {
			var frame struct {
				Event post `json:"event"`
			}
			if err := json.Unmarshal([]byte(sent["payload"].(string)), &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Event.Payload.ID == id {
				found = frame.Event
			}
		}
		return found
	}
	for name, byProgram := range map[string]bool{"a program": true, "the person": false} {
		check := func(t *testing.T, got post, words string) {
			t.Helper()
			if got.Payload.Body != words {
				t.Fatalf("the frame says %q, want %q", got.Payload.Body, words)
			}
			for _, writer := range []model.Actor{got.Actor, got.Payload.Author} {
				if writer.ID != "alice" || (writer.Act != nil) != byProgram {
					t.Errorf("the frame names %+v, want alice, and a program: %t", writer, byProgram)
				}
			}
		}
		t.Run("a comment that "+name+" edited", func(t *testing.T) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Nobody yet."}, "alice")
			words := "[planner](dispatch://agent/s1) please look, says " + name + "."
			edit(t, "/api/v1/comments/"+comment.ID, words, byProgram)
			if sent := testserver.SettledCommentDeliveries(t, database, comment.ID); len(sent) != 1 || sent[0].State != "sent" {
				t.Fatalf("the attempts of the edited comment = %#v, want one that was sent", sent)
			}
			check(t, last(t, comment.ID), words)
		})
		t.Run("a message that "+name+" edited", func(t *testing.T) {
			message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "First words.", "target": "session:s1", "delivery": "steer"}, "alice")
			if first := testserver.SettledMessageDelivery(t, database, message.ID, 1); first.State != "sent" {
				t.Fatalf("the first attempt = %#v, want it sent", first)
			}
			words := "Corrected by " + name + "."
			edit(t, "/api/v1/messages/"+message.ID, words, byProgram)
			again := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
			if again.Code != http.StatusCreated {
				t.Fatalf("send it again: status=%d body=%s", again.Code, again.Body)
			}
			if second := testserver.SettledMessageDelivery(t, database, message.ID, 2); second.State != "sent" {
				t.Fatalf("the second attempt = %#v, want it sent", second)
			}
			check(t, last(t, message.ID), words)
		})
		t.Run("a message that "+name+" edited in an older build", func(t *testing.T) {
			message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "First words.", "target": "session:s1", "delivery": "steer"}, "alice")
			if first := testserver.SettledMessageDelivery(t, database, message.ID, 1); first.State != "sent" {
				t.Fatalf("the first attempt = %#v, want it sent", first)
			}
			words := "Corrected in an older build by " + name + "."
			edit(t, "/api/v1/messages/"+message.ID, words, byProgram)
			apitest.SeedExec(t, database, "name the edit as an older build does",
				`update events set type = 'message.edited' where type = 'comment.edited' and payload->>'id' = $1`, message.ID)
			again := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
			if again.Code != http.StatusCreated {
				t.Fatalf("send it again: status=%d body=%s", again.Code, again.Body)
			}
			if second := testserver.SettledMessageDelivery(t, database, message.ID, 2); second.State != "sent" {
				t.Fatalf("the second attempt = %#v, want it sent", second)
			}
			check(t, last(t, message.ID), words)
		})
	}
}
