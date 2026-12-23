package outbox

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// No path of the Dispatch server writes expects_reply as the JSON literal false. A listener built
// before #2903 reads the field only as a string: a targeted send carrying false is answered 400,
// and a bus envelope carrying it fails that listener's decode and is acknowledged and dropped. So
// a server rolled ahead of the listeners of its deployment must say nothing about a reply rather
// than say false, until every listener of a deployment is at or after #2903.
//
// This test reads every event type the outbox can build an envelope for, taken from the
// contract's own DispatchEvent union (packages/contracts/src/dispatch-api-events.ts), so a type
// added there is covered here without an edit. Each is built as an issue's event and as a
// document's, the two owners envelope() has, marshalled as the bus marshals it, and refused if the
// field is present as anything but "optional" or "required".
//
// The server's own source is the code-rule analyzer expectsreply's (internal/lint/expectsreply):
// no non-test file under internal/dispatch names ExpectsReplyNone, the one value that marshals to
// false, under either package that declares it. That covers the paths no envelope of this package
// builds: the comment and message deliveries' HTTP body (internal/dispatch/api,
// internal/dispatch/envoy), whatever their delivery mode.
func TestNoDispatchServerPathWritesExpectsReplyFalse(t *testing.T) {
	t.Parallel()
	t.Run("no envelope the outbox builds carries false", func(t *testing.T) {
		t.Parallel()
		types := dispatchEventTypes(t)
		for _, eventType := range types {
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

// dispatchEventTypes uses the generated roster, including the architect event types.
func dispatchEventTypes(t *testing.T) []string {
	t.Helper()
	for _, required := range []string{"ask.answered", "artifact.approved"} {
		if !slices.Contains(contracts.DispatchEventTypes, required) {
			t.Fatalf("contracts.DispatchEventTypes holds no %s", required)
		}
	}
	return contracts.DispatchEventTypes
}
