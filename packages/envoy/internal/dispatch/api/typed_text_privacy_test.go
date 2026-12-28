package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// listenerFrameOf is the event of a published envelope as the listener frames it for a session held to
// project. The listener cannot resolve a reference that names no project, so it passes no reader of them.
func listenerFrameOf(t *testing.T, item contracts.Envelope, project string) string {
	t.Helper()
	var event map[string]json.RawMessage
	var payload map[string]json.RawMessage
	var kind string
	if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
		t.Fatalf("decode the envelope published to %s: %v", item.Topic, err)
	}
	if err := json.Unmarshal(event["type"], &kind); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(event["payload"], &payload); err != nil {
		t.Fatal(err)
	}
	sees := func(key string) bool { return key == project }
	projected, err := contracts.ProjectableDispatchEvent(kind).Apply(event["payload"], payload, project, sees, func() bool { return false }, nil)
	if err != nil {
		t.Fatalf("project the %s frame: %v", kind, err)
	}
	if projected != nil {
		event["payload"] = projected
	}
	if event["payload"], _, err = contracts.RedactDispatchActors(event["payload"], project, sees); err != nil {
		t.Fatalf("hide the actors of the %s frame: %v", kind, err)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// besideTyped is what is wrong with an answer that must carry typed and say nothing else of the hidden issue.
func besideTyped(answer, typed, hidden string) []string {
	var wrong []string
	if !strings.Contains(answer, typed) {
		wrong = append(wrong, "it does not carry the text as typed")
	}
	rest := strings.ReplaceAll(answer, typed, "")
	for _, own := range []string{sealedIssueTitle, sealedIssueStatus, hidden} {
		if strings.Contains(rest, own) {
			wrong = append(wrong, fmt.Sprintf("it adds %q", own))
		}
	}
	return wrong
}

func TestTypedTextThatNamesAHiddenItemStaysAsTyped(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	hidden := createdIssue(t, "file the hidden issue", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "VAULT", "title": sealedIssueTitle, "force": true}, recipientInsider)).Key
	requireTaken(t, "put the hidden issue away", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+hidden,
		map[string]any{"status": sealedIssueStatus}, recipientInsider), http.StatusOK)

	readers := []string{recipientOutside, recipientLimited}
	live := map[string]*socketClient{}
	for _, reader := range readers {
		live[reader] = rig.dialBuild(t, "dev", asUser(reader))
		subscribeEvents(t, live[reader], "events", nil)
	}
	typed := "Blocked by " + hidden + " until Monday, see dispatch://" + hidden + " first."
	comment := createThreadComment(t, rig.handler, rig.issue, map[string]any{"body": typed}, recipientInsider)
	awaitRelayAndOutboxIdle(t, rig.database)

	for _, reader := range readers {
		answers := map[string]string{}
		for _, path := range []string{
			"/api/v1/issues/" + rig.issue + "/comments", "/api/v2/issues/" + rig.issue + "/comments", "/api/v2/comments/" + comment.ID,
		} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader)
			requireTaken(t, path+" as "+reader, response, http.StatusOK)
			answers[path] = response.Body.String()
		}
		frame, event := eventOfType(t, live[reader], "events", "comment.created")
		if body := decodedBody(t, event.Payload); body != typed {
			t.Errorf("%s's live event carries the body %q, want %q", reader, body, typed)
		}
		answers["the live event"] = string(frame.Event)
		for what, answer := range answers {
			for _, wrong := range besideTyped(answer, typed, hidden) {
				t.Errorf("%s as %s reads it: %s: %s", what, reader, wrong, answer)
			}
			titled := strings.Replace(answer, typed, typed+" ("+sealedIssueTitle+")", 1)
			if len(besideTyped(titled, typed, hidden)) == 0 {
				t.Errorf("%s passes the check with the hidden issue's title added", what)
			}
		}
	}

	rig.published.mu.Lock()
	defer rig.published.mu.Unlock()
	framed := 0
	for _, item := range rig.published.items {
		if !strings.Contains(item.Payload, comment.ID) || !strings.Contains(item.Payload, `"comment.created"`) {
			continue
		}
		framed++
		frame := listenerFrameOf(t, item, "OPEN")
		for _, wrong := range besideTyped(frame, typed, hidden) {
			t.Errorf("the frame of %s for a session of OPEN: %s: %s", item.Topic, wrong, frame)
		}
	}
	if framed == 0 {
		t.Error("the outbox published no envelope of the comment, so no frame was read")
	}
}

func decodedBody(t *testing.T, payload json.RawMessage) string {
	t.Helper()
	var comment model.Comment
	if err := json.Unmarshal(payload, &comment); err != nil {
		t.Fatalf("decode the comment of an event: %v", err)
	}
	return comment.Body
}
