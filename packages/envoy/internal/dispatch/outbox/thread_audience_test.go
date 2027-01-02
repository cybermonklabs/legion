package outbox

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// TestAMessageKeepsTheStoredOrderOfItsFields: an event is published with the same bytes whether or not its stored text holds a field
// that no message carries.
func TestAMessageKeepsTheStoredOrderOfItsFields(t *testing.T) {
	t.Parallel()
	const shown = `"name":"plan.md","diff":{"b":1,"a":2},"version":3,"artifact_id":"a"`
	key := "COVE-1"
	publish := func(stored string) string {
		t.Helper()
		frame, err := envelope(model.Event{ID: 7, Type: "artifact.version", IssueKey: &key, Project: "COVE", Payload: json.RawMessage(stored)}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		return frame.Payload
	}
	want := publish(`{` + shown + `}`)
	if !strings.Contains(want, `"payload":{`+shown+`}`) {
		t.Fatalf("the message of an event with no such field is %s, want the stored text %s", want, shown)
	}
	for _, field := range unpublishedFields {
		for place, stored := range map[string]string{"first": `{"` + field + `":[{"id":"b"}],` + shown + `}`, "last": `{` + shown + `,"` + field + `":[{"id":"b"}]}`} {
			if got := publish(stored); got != want {
				t.Errorf("with %s %s the message is\n%s, want\n%s", field, place, got, want)
			}
		}
	}
}

// TestAPublishedEventHoldsNothingThatDispatchStoresForItself: whatever shape a writer gives the payload, its message leaves out
// the list of changed references with each word on its cut. It names no strategic priority of an issue and still says that they
// changed. The writer's own value stays whole.
func TestAPublishedEventHoldsNothingThatDispatchStoresForItself(t *testing.T) {
	t.Parallel()
	const stored = `{"id":"a","references_changed":[{"kind":"ask","id":"b","project":"COVE"}],"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"],` +
		`"references_changed_truncated_projects":{"issue":{"COVE":101}},` +
		`"changed":["advances"],"advances":[{"id":"goal"}],"advances_revision":7}`
	var mapped map[string]any
	if err := json.Unmarshal([]byte(stored), &mapped); err != nil {
		t.Fatal(err)
	}
	key := "COVE-1"
	for shape, payload := range map[string]any{"a map": mapped, "the stored text": json.RawMessage(stored)} {
		before, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := envelope(model.Event{ID: 7, Type: "issue.updated", IssueKey: &key, Project: "COVE", Payload: payload}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		var carried struct {
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(frame.Payload), &carried); err != nil {
			t.Fatal(err)
		}
		if got, want := slices.Sorted(maps.Keys(carried.Payload)), []string{"changed", "id"}; !slices.Equal(got, want) {
			t.Errorf("%s is published with the members %q, want %q", shape, got, want)
		}
		if after, err := json.Marshal(payload); err != nil || !bytes.Equal(after, before) {
			t.Errorf("publishing %s changed the writer's value from %s to %s, %v", shape, before, after, err)
		}
	}
}
