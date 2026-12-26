package legionacp

import (
	"encoding/json"
	"testing"
)

func TestStopContract(t *testing.T) {
	t.Parallel()
	for name, got := range map[string]string{
		"stop": MethodStop, "stop_complete": MethodStopComplete,
		"verify_pod_deleted": MethodVerifyPodDeleted, "retire_directory": MethodRetireDirectory,
		"retirements": MethodRetirements, "finish_retire": MethodFinishRetire,
	} {
		if want := "_" + Namespace + "/" + name; got != want {
			t.Errorf("method %s = %q, want %q", name, got, want)
		}
	}
	for _, test := range []struct {
		value any
		key   string
	}{
		{StateResult{Waiting: 3}, "waiting"},
		{VerifyPodDeletedParams{ExecutorID: "executor", Incarnation: "incarnation"}, "executorId"},
		{VerifyPodDeletedResult{Outcome: "unknown", Evidence: "termination_message", Reason: "pod still present"}, "reason"},
		{RetireDirectoryParams{Directory: "/work"}, "directory"},
		{RetireDirectoryResult{RetirementID: 9}, "retirementId"},
		{FinishRetireParams{RetirementID: 9, Removed: true}, "removed"},
	} {
		b, err := json.Marshal(test.value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			t.Fatal(err)
		}
		if _, ok := fields[test.key]; !ok {
			t.Errorf("%T: %q missing from %s", test.value, test.key, b)
		}
	}
}
