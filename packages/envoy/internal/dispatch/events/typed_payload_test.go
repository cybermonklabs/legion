package events

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAppendRefusesMapForDeclaredPayload(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	for _, kind := range []string{
		"deploy.recorded", "ask.anchor_refreshed", "ask.answered", "ask.asked_of", "ask.edited", "ask.follower_added",
		"ask.follower_removed", "ask.handed_back", "ask.opened", "ask.resolved", "ask.rewrite_failed", "ask.rewriting",
		"subscription.remove_requested", "subscription.removed",
	} {
		var batch store.WriteBatch
		if err := broker.QueueAppendWithLogins(&batch, model.Event{IssueKey: new("TEST-1"), Type: kind, Payload: map[string]any{"id": "one"}}, nil, func(model.Event) {}); err == nil {
			t.Errorf("append accepted a map for declared %s payload", kind)
		}
	}
}
