package outbox

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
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

// TestAPublishedEventHoldsNothingThatDispatchStoresForItself: whatever shape a writer gives the payload, its message leaves out
// the counts past the cap and keeps the marks of the cut, and the writer's own value stays whole.
func TestAPublishedEventHoldsNothingThatDispatchStoresForItself(t *testing.T) {
	t.Parallel()
	changes := model.ReferenceChanges{TruncatedKinds: []string{"issue"}, TruncatedProjects: map[string]map[string]int{"issue": {"COVE": 101}}}
	mapped := map[string]any{"id": "a"}
	model.NameReferenceChanges(mapped, changes)
	typed := struct {
		ID string `json:"id"`
		model.ReferenceChangesPayload
	}{"a", model.ReferenceChangesPayload{
		ReferencesChangedTruncated: true, ReferencesChangedTruncatedKinds: changes.TruncatedKinds, ReferencesChangedTruncatedProjects: changes.TruncatedProjects,
	}}
	stored, err := json.Marshal(typed)
	if err != nil {
		t.Fatal(err)
	}
	key := "COVE-1"
	for shape, payload := range map[string]any{"a map": mapped, "a struct": typed, "the stored text": json.RawMessage(stored)} {
		before, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := envelope(model.Event{ID: 7, Type: "comment.created", IssueKey: &key, Project: "COVE", Payload: payload}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		var carried struct {
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(frame.Payload), &carried); err != nil {
			t.Fatal(err)
		}
		if got, want := slices.Sorted(maps.Keys(carried.Payload)), []string{"id", "references_changed_truncated", "references_changed_truncated_kinds"}; !slices.Equal(got, want) {
			t.Errorf("%s is published with the members %q, want %q", shape, got, want)
		}
		if after, err := json.Marshal(payload); err != nil || !bytes.Equal(after, before) {
			t.Errorf("publishing %s changed the writer's value from %s to %s, %v", shape, before, after, err)
		}
	}
}
