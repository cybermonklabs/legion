package model

import (
	"bytes"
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
	t.Parallel()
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
	t.Parallel()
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

func TestDeployWrittenHoldsEachStoredMemberOfADeploy(t *testing.T) {
	t.Parallel()
	answerOnly := map[string]bool{"Receipt": true, "OrderOutcome": true}
	row, payload := reflect.TypeFor[Deploy](), reflect.TypeFor[DeployWrittenEventPayload]()
	for index := range row.NumField() {
		field := row.Field(index)
		held, holds := payload.FieldByName(field.Name)
		switch {
		case answerOnly[field.Name] && holds:
			t.Errorf("deploy.written holds %s, which only a route's answer carries", field.Name)
		case !answerOnly[field.Name] && (!holds || held.Type != field.Type || held.Tag != field.Tag):
			t.Errorf("deploy.written holds Deploy.%s as %v `%s`, want %v `%s`", field.Name, held.Type, held.Tag, field.Type, field.Tag)
		}
	}
	if want := row.NumField() - len(answerOnly) + 1; payload.NumField() != want {
		t.Errorf("deploy.written has %d members, want %d: each stored member of a deploy, and current", payload.NumField(), want)
	}
}

func TestRoutingPayloadRecordingsKeepNamedTargetsAndQuiet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind  string
		raw   string
		value any
	}{
		{"ask.answered", `{"named_targets":["session:recipient","role:reviewer"]}`, &AskAnsweredEventPayload{}},
		{"ask.resolved", `{"quiet":true}`, &AskEventPayload{}},
	} {
		if err := json.Unmarshal([]byte(tc.raw), tc.value); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatal(err)
		}
		var before, after map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.raw), &before); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &after); err != nil {
			t.Fatal(err)
		}
		for name, stored := range before {
			if string(after[name]) != string(stored) {
				t.Errorf("%s lost routing member %s: %s", tc.kind, name, encoded)
			}
		}
	}
}

func TestEveryEventTypeHasStoredPayloadRecordings(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/event_payloads/*.json")
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, kind := range contracts.DispatchEventTypes {
		known[kind] = false
	}
	declaredMembers := map[string]map[string]bool{}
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
		if stored, declared := payload.(storedEventPayload); declared {
			var members map[string]json.RawMessage
			if err := json.Unmarshal(recorded.Payload, &members); err != nil {
				t.Fatal(err)
			}
			if declaredMembers[recorded.Type] == nil {
				declaredMembers[recorded.Type] = map[string]bool{}
			}
			value, err := json.Marshal(stored.value)
			if err != nil {
				t.Fatal(err)
			}
			var roundTrip map[string]json.RawMessage
			if err := json.Unmarshal(value, &roundTrip); err != nil {
				t.Fatal(err)
			}
			for name, before := range members {
				declaredMembers[recorded.Type][name] = true
				if after, exists := roundTrip[name]; !exists || !reflect.DeepEqual(recordedJSON(t, before), recordedJSON(t, after)) {
					t.Errorf("%s (%s): declared payload lost or changed stored member %s", path, recorded.Type, name)
				}
			}
			shape := reflect.TypeOf(stored.value)
			for index := range shape.NumField() {
				name, _, _ := strings.Cut(shape.Field(index).Tag.Get("json"), ",")
				if name != "" && name != "-" {
					if _, seen := declaredMembers[recorded.Type][name]; !seen {
						declaredMembers[recorded.Type][name] = false
					}
				}
			}
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if !reflect.DeepEqual(recordedJSON(t, recorded.Payload), recordedJSON(t, encoded)) {
			t.Errorf("%s (%s): stored value changed on round trip", path, recorded.Type)
		}
	}
	for kind, members := range declaredMembers {
		for name, seen := range members {
			if !seen {
				t.Errorf("%s: no recording holds declared member %s", kind, name)
			}
		}
	}
	for kind, recorded := range known {
		if !recorded {
			t.Errorf("%s has no stored payload recording", kind)
		}
	}
}

func recordedJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}
