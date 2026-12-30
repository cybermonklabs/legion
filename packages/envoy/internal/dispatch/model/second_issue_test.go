package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheSecondIssueOfEveryRecordedPayloadIsItsStoredMember(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/event_payloads/*.json")
	if err != nil {
		t.Fatal(err)
	}
	told := map[string]bool{}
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
			t.Fatalf("%s: %v", path, err)
		}
		var members map[string]any
		if err := json.Unmarshal(recorded.Payload, &members); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		member, want := members["child_key"]
		if !want {
			member, want = members["issue"]
		}
		wantKey, _ := member.(string)
		payload, err := DecodeEventPayload(recorded.Type, recorded.Payload)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if key, got := SecondIssue(Event{Type: recorded.Type, Payload: payload}); key != wantKey || got != want {
			t.Errorf("%s (%s): the second issue is %q (%t), and the stored member is %q (%t)", path, recorded.Type, key, got, wantKey, want)
		}
		if want {
			told[recorded.Type] = true
		}
	}
	if len(told) < 7 {
		t.Errorf("only %v are recorded with a second issue", told)
	}
	if key, got := SecondIssue(Event{Type: "child.status", Payload: UndecodedEventPayload(`{"child_key":7}`)}); key != "" || !got {
		t.Errorf("an event that does not decode tells of %q (%t), want no key and that it may tell of one", key, got)
	}
}
