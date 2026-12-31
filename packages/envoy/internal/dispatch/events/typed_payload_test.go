package events

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAppendRefusesMapForDeclaredPayload(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	var batch store.WriteBatch
	err := broker.QueueAppendWithLogins(&batch, model.Event{IssueKey: new("TEST-1"), Type: "deploy.recorded", Payload: map[string]any{"repo": "acme/widgets"}}, nil, func(model.Event) {})
	if err == nil {
		t.Fatal("append accepted a map for declared deploy.recorded payload")
	}
}
