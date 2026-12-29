package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestDeclaredEventPayloadKeepsStoredMembers(t *testing.T) {
	raw := []byte(`{"repo":"acme/widgets","program":"worker","commit":"abc","deployed_at":"2026-01-02T03:04:05Z","source":"route","future":{"count":9007199254740993}}`)
	payload, err := DecodeEventPayload("deploy.recorded", raw)
	if err != nil {
		t.Fatal(err)
	}
	event := Event{Type: "deploy.recorded", Payload: payload}
	value, err := DeployRecorded.Payload(event)
	if err != nil || value.Repo != "acme/widgets" || value.Program != "worker" || !value.DeployedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("decoded payload = %+v (%v)", value, err)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != string(raw) {
		t.Fatalf("stored payload changed: %s", encoded)
	}
}

func TestDeclaredEventPayloadRejectsWrongShape(t *testing.T) {
	for _, raw := range []string{`{"repo":7}`, `null`, `[]`, `"deploy"`} {
		if _, err := DecodeEventPayload("deploy.recorded", []byte(raw)); err == nil {
			t.Errorf("decoded %s as deploy.recorded", raw)
		}
	}
	owner := Event{IssueKey: new("TEST-1")}
	event := DeployRecorded.New(owner, Actor{Kind: "system", ID: "deploy"}, DeployRecordedEventPayload{Repo: "acme/widgets"})
	if event.Type != "deploy.recorded" || event.IssueKey != owner.IssueKey {
		t.Fatalf("constructed event = %+v", event)
	}
	if err := CheckEventPayload(event.Type, event.Payload); err != nil {
		t.Fatal(err)
	}
	if err := CheckEventPayload(event.Type, map[string]any{"repo": "acme/widgets"}); err == nil {
		t.Fatal("accepted a map for deploy.recorded")
	}
}

func TestRoutingPayloadRecordingsKeepNamedTargetsAndQuiet(t *testing.T) {
	for _, tc := range []struct {
		kind string
		raw string
		value any
	}{
		{"ask.answered", `{"named_targets":["session:recipient","role:reviewer"]}`, &AskAnsweredEventPayload{}},
		{"ask.resolved", `{"quiet":true}`, &AskEventPayload{}},
	} {
		if err := json.Unmarshal([]byte(tc.raw), tc.value); err != nil { t.Fatal(err) }
		encoded, err := json.Marshal(tc.value)
		if err != nil { t.Fatal(err) }
		var before, after map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.raw), &before); err != nil { t.Fatal(err) }
		if err := json.Unmarshal(encoded, &after); err != nil { t.Fatal(err) }
		for name, stored := range before {
			if string(after[name]) != string(stored) { t.Errorf("%s lost routing member %s: %s", tc.kind, name, encoded) }
		}
	}
}

func TestEveryEventTypeHasStoredPayloadRecordings(t *testing.T) {
	paths, err := filepath.Glob("testdata/event_payloads/*.json")
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, kind := range contracts.DispatchEventTypes {
		known[kind] = false
	}
	for _, path := range paths {
		if strings.HasSuffix(path, "event_payloads_sources.json") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var recorded struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &recorded); err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if _, exists := known[recorded.Type]; !exists {
			t.Errorf("%s: unknown event type %q", path, recorded.Type)
			continue
		}
		known[recorded.Type] = true
		payload, err := DecodeEventPayload(recorded.Type, recorded.Payload)
		if err != nil {
			t.Errorf("%s (%s): %v", path, recorded.Type, err)
			continue
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		var before, after any
		if err := json.Unmarshal(recorded.Payload, &before); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &after); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Errorf("%s (%s): stored value changed on round trip", path, recorded.Type)
		}
	}
	for kind, recorded := range known {
		if !recorded {
			t.Errorf("%s has no stored payload recording", kind)
		}
	}
}
