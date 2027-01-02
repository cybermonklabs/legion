package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEveryRecordedPayloadNamesThePostOfItsStoredMembers(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/event_payloads/*.json")
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "event_payloads_sources.json") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var recorded struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		var members map[string]any
		if err := json.Unmarshal(raw, &recorded); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if err := json.Unmarshal(recorded.Payload, &members); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		payload, err := DecodeEventPayload(recorded.Type, recorded.Payload)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		got, err := EventPostOf(Event{Type: recorded.Type, Payload: payload})
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		want := eventPostOfMembers(recorded.Type, members)
		switch family, _, _ := strings.Cut(recorded.Type, "."); family {
		case "ask", "comment", "message":
		default:
			got, want = EventPost{AskID: got.AskID}, EventPost{AskID: want.AskID}
		}
		if got != want {
			t.Errorf("%s (%s): the payload names the post %+v, and its stored members %+v", path, recorded.Type, got, want)
		}
		if _, declared := payloadDeclarations[recorded.Type]; declared && want.AskID != "" {
			asked++
		}
	}
	if asked == 0 {
		t.Error("no recording of a declared payload names an ask, so none tests its reader")
	}
}

func TestThePostOfAnEventInAPayloadFormNotReadHereIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		event   Event
		refused bool
	}{
		"a comment":                           {Event{Type: "comment.created", Payload: Comment{ID: "c-1"}}, true},
		"a message":                           {Event{Type: "message.created", Payload: json.RawMessage(`{"id":"m-1"}`)}, true},
		"an ask":                              {Event{Type: "ask.opened", Payload: Ask{ID: "a-1"}}, true},
		"a declared wait in another form":     {Event{Type: "workflow.wait.declared", Payload: json.RawMessage(`{"ask_id":"a-1"}`)}, true},
		"a declared wait that did not decode": {Event{Type: "workflow.wait.declared", Payload: UndecodedEventPayload(`{"ask_id":1}`)}, true},
		"a declared type that names nobody":   {Event{Type: "workflow.wait.acknowledged", Payload: WorkflowWaitAcknowledgedEventPayload{WaitID: "w-1"}}, false},
	} {
		post, err := EventPostOf(tc.event)
		if (err != nil) != tc.refused || post != (EventPost{}) {
			t.Errorf("%s: the post is %+v and the error %v, want none and a refusal: %t", name, post, err, tc.refused)
		}
	}
}

func eventPostOfMembers(kind string, members map[string]any) EventPost {
	member := func(name string) string { value, _ := members[name].(string); return value }
	post := EventPost{ID: member("id"), AskID: member("ask_id"), ReplyTo: member("reply_to")}
	if kind == "ask.answered" {
		answer, _ := members["answer"].(map[string]any)
		post.AnsweredBy, _ = answer["user"].(string)
	}
	if family, delivery := strings.CutSuffix(kind, ".delivery"); delivery {
		post.DeliveredID, post.Target = member(family+"_id"), member("target")
		attempt, _ := members["attempt"].(float64)
		post.Attempt = int(attempt)
	}
	return post
}
