package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWriteRecipientSelectionKeepsAgentAnswerPartiesWithoutNotify(t *testing.T) {
	item := &batchEvent{pendingEvent: pendingEvent{event: model.Event{
		Type: "ask.answered", Actor: model.Actor{Kind: "session", ID: "writer"},
		Payload: map[string]any{"named_targets": []any{"session:recipient", "role:reviewer"}},
	}}}
	item.item.Topic = "notifications.dispatch.issue.T-1"
	selected, err := eventDestinations(item, &lookups{})
	if err != nil {
		t.Fatal(err)
	}
	if len(selected.list) != 3 {
		t.Fatalf("destinations = %#v, want owner, session and role", selected.list)
	}
}
