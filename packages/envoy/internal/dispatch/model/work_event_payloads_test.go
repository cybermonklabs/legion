package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWorkRecordPayloadsStoreExactlyWhatTheirWritersRecorded(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{
		"workflow.report.accepted", "workflow.task.changed", "workflow.task.github_readiness.changed",
		"workflow.wait.acknowledged", "workflow.wait.declared",
		"result.recorded", "result.retracted", "result.superseded",
		"check.state_changed", "step.recorded", "plan.recorded", "handoff.recorded",
		"pull_request.finalized", "decision.kept", "controller.feed",
	} {
		paths, err := filepath.Glob("testdata/event_payloads/" + kind + "-*.json")
		if err != nil || len(paths) == 0 {
			t.Fatalf("find the recordings of %s: %d (%v)", kind, len(paths), err)
		}
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var recorded struct {
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal(raw, &recorded); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			payload, err := DecodeEventPayload(kind, recorded.Payload)
			if err != nil {
				t.Errorf("%s: %v", path, err)
				continue
			}
			stored, declared := payload.(storedEventPayload)
			if !declared {
				t.Errorf("%s has no declared payload type", kind)
				break
			}
			written, err := json.Marshal(stored.value)
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			want := recordedJSON(t, recorded.Payload)
			if members, held := want.(map[string]any); held {
				for _, name := range retiredPayloadMembers[reflect.TypeOf(stored.value)] {
					delete(members, name)
				}
			}
			if !reflect.DeepEqual(want, recordedJSON(t, written)) {
				t.Errorf("%s: %T stores %s, want exactly the recorded %v without its retired members", path, stored.value, written, want)
			}
		}
	}
}
