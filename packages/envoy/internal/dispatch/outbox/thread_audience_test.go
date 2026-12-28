package outbox

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAgentTopicEnvelopeOmitsStoredThreadAudience(t *testing.T) {
	t.Parallel()
	key := "COVE-1"
	stored := json.RawMessage(`{"body":"Read this.","thread_logins":["subscriber@example.com"],"details":{"thread_logins":[]}}`)
	event := model.Event{ID: 7, Type: "comment.created", IssueKey: &key, Project: "COVE", Payload: stored}
	frame, err := envelope(event, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var carried struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(frame.Payload), &carried); err != nil {
		t.Fatal(err)
	}
	if _, present := carried.Payload["thread_logins"]; present {
		t.Errorf("agent topic %s exposes the stored routing list: %s", frame.Topic, frame.Payload)
	}
	if string(carried.Payload["body"]) != `"Read this."` || string(carried.Payload["details"]) != `{"thread_logins":[]}` {
		t.Errorf("agent topic lost unrelated event fields: %s", frame.Payload)
	}
	if string(event.Payload.(json.RawMessage)) != `{"body":"Read this.","thread_logins":["subscriber@example.com"],"details":{"thread_logins":[]}}` {
		t.Errorf("the stored payload was modified: %s", event.Payload)
	}
}
