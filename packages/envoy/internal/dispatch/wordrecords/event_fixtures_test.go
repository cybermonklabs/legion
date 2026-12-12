package wordrecords

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Each event type the records job reads has a stored payload capture. Restored asks and carried
// approvals retain the metadata that distinguishes them from ordinary events.
func TestEveryRecordsEventTypeHasACapturedPayload(t *testing.T) {
	t.Parallel()
	type fixture struct {
		name, eventType string
		restored        bool
		carriesVersion  int
	}
	fixtures := make([]fixture, 0, len(store.WordRecordsEventTypes)+2)
	for _, eventType := range store.WordRecordsEventTypes {
		fixtures = append(fixtures, fixture{name: eventType, eventType: eventType})
	}
	fixtures = append(fixtures,
		fixture{name: "ask.opened.restored", eventType: "ask.opened", restored: true},
		fixture{name: "artifact.approved.carried", eventType: "artifact.approved", carriesVersion: 1},
	)
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			path := filepath.Join("testdata", "events", fixture.name+".json")
			// Read at runtime so an absent directory fails for each event type.
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read captured %s payload from %s: %v", fixture.eventType, path, err)
			}
			var envelope map[string]json.RawMessage
			if err := json.Unmarshal(data, &envelope); err != nil {
				t.Fatalf("decode stored event %s: %v", path, err)
			}
			for _, field := range []string{"id", "type", "actor", "payload", "issue_key", "artifact_id", "project_key", "created_at"} {
				if _, ok := envelope[field]; !ok {
					t.Fatalf("%s has no %s field, want a captured stored-event envelope", path, field)
				}
			}
			var eventType string
			if err := json.Unmarshal(envelope["type"], &eventType); err != nil {
				t.Fatalf("decode event type in %s: %v", path, err)
			}
			if eventType != fixture.eventType {
				t.Fatalf("%s has event type %q, want %q", path, eventType, fixture.eventType)
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(envelope["payload"], &payload); err != nil {
				t.Fatalf("decode %s payload in %s: %v", eventType, path, err)
			}
			if len(payload) == 0 {
				t.Fatalf("%s has no captured %s payload", path, eventType)
			}

			var restored bool
			if raw, ok := payload["restored"]; ok {
				if err := json.Unmarshal(raw, &restored); err != nil {
					t.Fatalf("decode restored in %s: %v", path, err)
				}
			}
			if restored != fixture.restored {
				t.Errorf("%s restored = %t, want %t", path, restored, fixture.restored)
			}
			var carriesVersion *int
			if raw, ok := payload["carries_version"]; ok {
				if err := json.Unmarshal(raw, &carriesVersion); err != nil {
					t.Fatalf("decode carries_version in %s: %v", path, err)
				}
			}
			if fixture.carriesVersion == 0 {
				if carriesVersion != nil {
					t.Errorf("%s carries_version = %d, want null or absent for an ordinary event", path, *carriesVersion)
				}
			} else if carriesVersion == nil {
				t.Errorf("%s has no carries_version, want %d", path, fixture.carriesVersion)
			} else if *carriesVersion != fixture.carriesVersion {
				t.Errorf("%s carries_version = %d, want %d", path, *carriesVersion, fixture.carriesVersion)
			}
		})
	}
}
