package wordrecords

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// writerPaths are the captures of the writers that append one person text more than once, or a
// text that is not the event actor's: each capture's events in the order the writers appended
// them, and how many person texts the path holds.
var writerPaths = []struct {
	name       string
	eventTypes []string
	distinct   int
}{
	{"review.request", []string{"ask.answered", "artifact.approved", "artifact.approved"}, 1},
	{"approval.carry.request", []string{"ask.answered", "artifact.approved"}, 0},
	{"asks.reopened", []string{"ask.opened", "ask.opened", "ask.opened", "ask.opened"}, 1},
	{"approval.reopened.refused", []string{"ask.resolved"}, 0},
	{"command.comment", []string{"message.created", "comment.created"}, 1},
}

type writerPathCapture struct {
	Command  string
	Producer string
	Events   []struct {
		Event json.RawMessage
		Texts []store.WordRecordsText
	}
}

func capturedWriterPath(t *testing.T, name string) writerPathCapture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "events", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var capture writerPathCapture
	if err := json.Unmarshal(data, &capture); err != nil {
		t.Fatal(err)
	}
	if capture.Command == "" || capture.Producer == "" {
		t.Fatalf("%s has no capture command or producer", name)
	}
	return capture
}

// Each event type the records job reads has a stored payload capture, and so does each writer path
// of writerPaths. Restored asks and carried approvals retain the metadata that distinguishes them
// from ordinary events.
func TestEveryRecordsEventTypeHasACapturedPayload(t *testing.T) {
	t.Parallel()
	for _, path := range writerPaths {
		t.Run(path.name, func(t *testing.T) {
			capture := capturedWriterPath(t, path.name)
			if len(capture.Events) != len(path.eventTypes) {
				t.Fatalf("captured %d events, want %d", len(capture.Events), len(path.eventTypes))
			}
			for i, item := range capture.Events {
				var envelope map[string]json.RawMessage
				if err := json.Unmarshal(item.Event, &envelope); err != nil {
					t.Fatal(err)
				}
				for _, field := range []string{"id", "type", "actor", "payload", "issue_key", "artifact_id", "project_key", "created_at"} {
					if _, ok := envelope[field]; !ok {
						t.Errorf("event %d has no %s", i, field)
					}
				}
				event := decodeCapturedEvent(t, item.Event)
				if event.Type != path.eventTypes[i] {
					t.Errorf("event %d type = %q, want %q", i, event.Type, path.eventTypes[i])
				}
			}
		})
	}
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
