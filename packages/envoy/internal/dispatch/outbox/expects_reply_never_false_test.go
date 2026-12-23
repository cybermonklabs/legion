package outbox

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestNoDispatchServerPathWritesExpectsReplyFalse(t *testing.T) {
	t.Parallel()
	t.Run("no envelope the outbox builds carries false", func(t *testing.T) {
		t.Parallel()
		for _, required := range []string{"ask.answered", "artifact.approved"} {
			if !slices.Contains(contracts.DispatchEventTypes, required) {
				t.Fatalf("generated event roster is missing %s", required)
			}
		}
		for _, eventType := range contracts.DispatchEventTypes {
			for _, owner := range []struct {
				name  string
				event model.Event
			}{
				{name: "on an issue", event: model.Event{ID: 1, IssueKey: new("T-1")}},
				{name: "on a document", event: model.Event{
					ID: 2, Project: "TEST", ArtifactID: new("00000000-0000-0000-0000-000000000040"),
				}},
			} {
				t.Run(eventType+" "+owner.name, func(t *testing.T) {
					t.Parallel()
					event := owner.event
					event.Type = eventType
					event.CreatedAt = fixtureTime
					event.Payload = map[string]any{
						"id":          "00000000-0000-0000-0000-000000000030",
						"artifact_id": "00000000-0000-0000-0000-000000000040",
						"answer":      "Approve",
						"urgency":     "high",
					}
					item, err := envelope(event, "spec", nil)
					if err != nil {
						t.Fatalf("envelope: %v", err)
					}
					if err := item.Validate(); err != nil {
						t.Fatalf("validate envelope: %v", err)
					}
					raw, err := json.Marshal(item)
					if err != nil {
						t.Fatalf("marshal envelope: %v", err)
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(raw, &fields); err != nil {
						t.Fatalf("decode envelope %s: %v", raw, err)
					}
					got, present := fields["expects_reply"]
					if !present {
						return
					}
					if word := string(got); word != `"optional"` && word != `"required"` {
						t.Fatalf("expects_reply of %s = %s, want it absent, \"optional\" or \"required\"", eventType, word)
					}
				})
			}
		}
	})
}
