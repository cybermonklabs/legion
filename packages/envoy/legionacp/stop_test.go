package legionacp

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestStopContract(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		value any
		key   string
	}{
		{WaitingFor{OpenCalls: []OpenCall{{CallID: "call-1", ExecutorID: "executor-1"}}}, "openCalls"},
		{WaitingFor{Quarantined: []string{"session-1"}}, "quarantined"},
		{WaitingFor{LegacyNamespaces: []string{"call-9"}}, "legacyNamespaces"},
		{OpenCall{CallID: "call-1", ExecutorID: "executor-1"}, "executorId"},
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

// A pending report crosses the wire with each open call's own executor, so a reader can tell
// which executor still owes evidence for which call.
func TestPendingReportSurvivesTheWire(t *testing.T) {
	t.Parallel()
	want := StateResult{
		Activity:  "stopping",
		OpenCalls: []string{"call-1", "call-2"},
		Stopping:  []PendingStop{{RequestSeq: 7, DeliveryID: "stop:root:7", PendingSeconds: 42}},
		WaitingFor: WaitingFor{
			OpenCalls: []OpenCall{
				{CallID: "call-1", ExecutorID: "executor-1"},
				{CallID: "call-2", ExecutorID: "executor-2"},
				{CallID: "call-3"},
			},
			AwaitingEvidence: []EvidenceWait{{ExecutorID: "executor-1", Incarnation: "incarnation-1", Evidence: "reaper", Generation: 2}},
			Children:         []string{"child-1"},
			Quarantined:      []string{"child-2"},
			LegacyNamespaces: []string{"call-9"},
		},
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got StateResult
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("state after the wire = %+v, want %+v", got, want)
	}
	for i, call := range got.WaitingFor.OpenCalls {
		if call != want.WaitingFor.OpenCalls[i] {
			t.Errorf("open call %d = %+v, want %+v", i, call, want.WaitingFor.OpenCalls[i])
		}
	}
	if got.WaitingFor.OpenCalls[2].ExecutorID != "" {
		t.Errorf("a call with no executor read %q", got.WaitingFor.OpenCalls[2].ExecutorID)
	}
}
