package outbox

import (
	"encoding/json"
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
// The test reads the generated Dispatch event roster and builds an issue and a document
// envelope for each type. It marshals them as the bus does and refuses expects_reply
// values other than an omitted field, "optional", or "required".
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
