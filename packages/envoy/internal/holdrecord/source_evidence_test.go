package holdrecord

import (
	"fmt"
	"maps"
	"reflect"
	"testing"
)

// sourceRestoreEvidence is journal input, not the stream's shared recovery-record format. A
// completion entry carries the leader read-back's proof without changing the original incomplete
// entry. The route, not the journal, must obtain and validate the actual leader evidence.
func sourceRestoreEvidence(completed bool) map[string]string {
	const origin = "KV_envoy_test_context_records"
	inputs := map[string]string{
		"lost_at": "2026-12-01T00:00:00Z", "recovery_point": "2026-11-30T23:45:00Z",
		"bucket": "archive-bucket", "manifest": "backups/manifests/original.json", "manifest_generation": "41",
		"planned_stream_id." + origin: "planned-origin", "planned_stream_id.ENVOY_TEST_CONTEXT": "planned-destination",
		"preflight_replaced_stream_id." + origin: "original-origin", "preflight_replaced_stream_id.ENVOY_TEST_CONTEXT": "original-destination",
		"source_epoch." + origin: "7", "sync_completed." + origin: "false",
	}
	if completed {
		inputs["sync_completed."+origin] = "true"
		inputs["sync_proof."+origin] = `{"origin_stream_id":"original-origin","source_epoch":7,"nonce":"original-sync","source_revision":101,"destination_leader":"leader-a","destination_sequence":83}`
	}
	return inputs
}

// These scenarios cover journal transitions and evidence retention only. The route must prove
// stream ownership, archive validity and sync correctness in separate runtime tests.
func modelSourceRestoreEvidenceRows(t *testing.T) {
	for _, scenario := range []struct {
		name                      string
		withProof, partialRestart bool
	}{
		{name: "incomplete original evidence"},
		{name: "serialized sync proof intent", withProof: true},
		{name: "partial restart evidence", withProof: true, partialRestart: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			original := sourceRestoreEvidence(false)
			ops := []Operation{{Command: CommandSet, State: StateDone},
				{Command: commandStoreRestore, State: StateIntent, Inputs: maps.Clone(original)}}
			d := Done{Workflow: WorkflowStoreRecovery, Ops: ops}
			if scenario.withProof {
				if err := Decide(d, Request{Command: commandStoreRestore}); err != nil {
					t.Fatalf("same serialized restore cannot append its sync proof: %v", err)
				}
				d.Ops = append(d.Ops, Operation{Command: commandStoreRestore, State: StateIntent, Inputs: sourceRestoreEvidence(true)})
			}
			if !reflect.DeepEqual(d.Ops[1].Inputs, original) {
				t.Fatal("the sync proof rewrote the original incomplete intent")
			}
			command := commandStoreRestore
			if scenario.partialRestart {
				d.Ops = append(d.Ops, Operation{Command: commandStoreRestore, State: StateStop,
					Outputs: map[string]string{stopLeftKey: "restore remains unresolved"}})
				if err := Decide(d, Request{Command: commandStoreRestoreRestart}); err != nil {
					t.Fatalf("partial restart was not admitted: %v", err)
				}
				rerun := sourceRestoreEvidence(true)
				rerun["planned_stream_id.KV_envoy_test_context_records"] = "partial-restoration"
				d.Ops = append(d.Ops, Operation{Command: commandStoreRestoreRestart, State: StateIntent, Inputs: rerun})
				command = commandStoreRestoreRestart
			}
			if err := Decide(d, Request{Command: command}); err != nil {
				t.Fatalf("crash rerun was stranded: %v", err)
			}
			d.Ops = append(d.Ops, Operation{Command: command, State: StateStop,
				Outputs: map[string]string{stopLeftKey: "serialized restore remains unresolved"}})
			d.Complete = true // Even a stale complete flag must not override the operations' fence.
			if !UnresolvedRestore(d.Ops) || Decide(d, Request{Command: CommandRelease}) == nil ||
				Decide(d, Request{Command: commandStoreNewEpoch}) == nil || Decide(d, Request{Command: commandStoreRestore}) == nil {
				t.Fatal("an uncertain source restore cleared the recovery fence")
			}
			if err := Decide(d, Request{Command: commandStoreRestoreRestart}); err != nil {
				t.Fatalf("the unresolved restore lost its restart route: %v", err)
			}
			if err := Decide(d, Request{Command: CommandAbort}); err != nil {
				t.Fatalf("the unresolved restore lost its terminal abort route: %v", err)
			}
			kept := withStopRecords(map[string]string{
				"restore_intent.1.lost_at":  "forged-later-fault",
				"restore_intent.999.forged": "not from the journal",
				"left.999":                  "not from a stop",
			}, d)
			if _, exists := kept["restore_intent.999.forged"]; exists {
				t.Fatal("abort accepted forged restore evidence")
			}
			if _, exists := kept["left.999"]; exists {
				t.Fatal("abort accepted a forged stop record")
			}
			for index, op := range d.Ops {
				if op.State != StateIntent || !restoreFamily(op.Command) {
					continue
				}
				for key, value := range op.Inputs {
					if kept[fmt.Sprintf("restore_intent.%d.%s", index, key)] != value {
						t.Fatalf("abort discarded original restore evidence %d/%s", index, key)
					}
				}
			}
			d.Ops = append(d.Ops, Operation{Command: CommandAbort, State: StateIntent, Inputs: kept},
				Operation{Command: CommandAbort, State: StateDone})
			d.Complete = false
			if !UnresolvedRestore(d.Ops) || Decide(d, Request{Command: commandStoreRestoreRestart}) == nil ||
				Decide(d, Request{Command: CommandRelease}) == nil {
				t.Fatal("terminal abort certified recovery or admitted another command")
			}
		})
	}
}
