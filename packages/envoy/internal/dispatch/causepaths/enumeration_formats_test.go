package causepaths

import (
	"testing"
	"time"
)

// Production's Pod events name the container in involvedObject.fieldPath, including init
// sidecars; scheduling and image events happen before a process starts. Neither a pod that never
// scheduled, nor a Pending pod its ReplicaSet deleted, nor a sidecar that started proves the
// serving process ran. Leaving those out keeps every pod that did serve or stop in the hour: one
// running at the hour's start and killed in it, one started and killed inside it with no line
// written, one evicted, and one deleted after it ran.
func TestEnumerationKeepsEveryServedOrStoppedProcessAndNoPendingPod(t *testing.T) {
	t.Parallel()
	from, to := hourStart, hourStart.Add(time.Hour)
	serving := "spec.containers{envoy-dispatch}"
	events := []Event{
		{Time: from.Add(-time.Minute), Pod: "dispatch-pending", Kind: "Pod", Reason: "Scheduled"},
		{Time: from.Add(time.Minute), Pod: "dispatch-pending", Kind: "Pod", Reason: "FailedScheduling"},
		{Time: from.Add(time.Minute), Pod: "dispatch-created", Kind: "ReplicaSet", Reason: "SuccessfulCreate"},
		{Time: from.Add(2 * time.Minute), Pod: "dispatch-created", Kind: "Pod", Reason: "Pulled", FieldPath: serving},
		{Time: from.Add(3 * time.Minute), Pod: "dispatch-created", Kind: "Pod", Reason: "Created", FieldPath: serving},
		{Time: from.Add(4 * time.Minute), Pod: "dispatch-created", Kind: "ReplicaSet", Reason: "SuccessfulDelete"},
		{Time: from.Add(-time.Minute), Pod: "dispatch-sidecar", Kind: "Pod", Reason: "Started", FieldPath: "spec.initContainers{database-proxy}"},
		{Time: from.Add(time.Minute), Pod: "dispatch-sidecar", Kind: "Pod", Reason: "Killing", FieldPath: "spec.initContainers{database-proxy}"},
		{Time: from.Add(-time.Minute), Pod: "dispatch-served", Kind: "Pod", Reason: "Started", FieldPath: serving},
		{Time: from.Add(30 * time.Minute), Pod: "dispatch-served", Kind: "Pod", Reason: "Killing", FieldPath: serving},
		{Time: from.Add(10 * time.Minute), Pod: "dispatch-brief", Kind: "Pod", Reason: "Started", FieldPath: serving},
		{Time: from.Add(11 * time.Minute), Pod: "dispatch-brief", Kind: "Pod", Reason: "Killing", FieldPath: serving},
		{Time: from.Add(-time.Hour), Pod: "dispatch-evicted", Kind: "Pod", Reason: "Started", FieldPath: serving},
		{Time: from.Add(20 * time.Minute), Pod: "dispatch-evicted", Kind: "Pod", Reason: "Evicted"},
		{Time: from.Add(-time.Hour), Pod: "dispatch-deleted", Kind: "Pod", Reason: "Started", FieldPath: serving},
		{Time: from.Add(40 * time.Minute), Pod: "dispatch-deleted", Kind: "ReplicaSet", Reason: "SuccessfulDelete"},
	}
	got, err := Enumerate(from, to, "dispatch-", ContainerEvents(events, "envoy-dispatch"), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"dispatch-brief": false, "dispatch-deleted": true, "dispatch-evicted": true, "dispatch-served": true}
	if len(got.Processes) != len(want) || got.Logger {
		t.Fatalf("rollout reads %v (logger %t), want %v, none of which writes the transaction log", got.Sources(), got.Logger, want)
	}
	for _, process := range got.Processes {
		running, ok := want[process.Source]
		if !ok || process.Running != running || len(process.Events) == 0 {
			t.Errorf("%s reads running=%t with events %+v, want listed with running=%t and its stop", process.Source, process.Running, process.Events, running)
		}
	}
}
