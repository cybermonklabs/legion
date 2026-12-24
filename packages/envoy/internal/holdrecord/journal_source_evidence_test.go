package holdrecord_test

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// These broker-backed scenarios prove journal serialization and retention across a broker
// restart. Stream ownership, archive validity and sync correctness are separate runtime proofs.
func storeRecoverySourceEvidenceRows(t *testing.T) {
	for _, scenario := range []struct {
		name                      string
		withProof, partialRestart bool
	}{
		{name: "incomplete original evidence"},
		{name: "serialized sync proof intent", withProof: true},
		{name: "partial restart evidence", withProof: true, partialRestart: true},
	} {
		t.Run("source restore evidence/"+scenario.name, func(t *testing.T) {
			ctx := context.Background()
			r := newRig(t)
			c := r.client(t)
			const id, restore, restart = "h-source-evidence", "store restore", "store restore-restart"
			held := hold(t, c, id, holdrecord.WorkflowStoreRecovery, nil)
			original := holdrecord.SourceRestoreEvidenceForTest(false)
			if _, err := c.Admit(ctx, id, cmd(restore), maps.Clone(original)); err != nil {
				t.Fatal(err)
			}
			before, _ := journal(t, c, id)
			first, ok := before.Latest(restore, holdrecord.StateIntent)
			if !ok || !maps.Equal(first.Inputs, original) {
				t.Fatal("the original incomplete intent did not retain its evidence")
			}
			if scenario.withProof {
				if _, err := c.Admit(ctx, id, cmd(restore), holdrecord.SourceRestoreEvidenceForTest(true)); err != nil {
					t.Fatalf("append the serialized restore's sync proof: %v", err)
				}
			}
			command := restore
			if scenario.partialRestart {
				if err := c.AppendStopLeft(ctx, id, restore, "restore stopped", "restore remains unresolved"); err != nil {
					t.Fatal(err)
				}
				rerun := holdrecord.SourceRestoreEvidenceForTest(true)
				rerun["planned_stream_id.KV_envoy_test_context_records"] = "partial-restoration"
				if _, err := c.Admit(ctx, id, cmd(restart), rerun); err != nil {
					t.Fatal(err)
				}
				command = restart
			}
			recorded, _ := journal(t, c, id)
			r.Restart()
			c = r.client(t)
			readBack, _ := journal(t, c, id)
			if !reflect.DeepEqual(before.Ops, readBack.Ops[:len(before.Ops)]) || !reflect.DeepEqual(recorded.Ops, readBack.Ops) {
				t.Fatal("broker restart changed original identities, backup references or sync evidence")
			}
			expected := holdrecord.SourceRestoreEvidenceForTest(scenario.withProof)
			if scenario.partialRestart {
				expected["planned_stream_id.KV_envoy_test_context_records"] = "partial-restoration"
			}
			pending, ok := readBack.Latest(command, holdrecord.StateIntent)
			if !ok || !maps.Equal(pending.Inputs, expected) {
				t.Fatal("broker restart lost the pending intent's evidence")
			}
			if err := c.AppendStopLeft(ctx, id, command, scenario.name, "serialized restore remains unresolved"); err != nil {
				t.Fatal(err)
			}
			for _, command := range []string{holdrecord.CommandRelease, "store new-epoch", restore} {
				if _, err := c.Admit(ctx, id, cmd(command), nil); err == nil {
					t.Fatalf("unresolved source restore admitted %s", command)
				}
			}
			unresolved, _ := journal(t, c, id)
			if unresolved.Complete || !holdrecord.UnresolvedRestore(unresolved.Ops) {
				t.Fatal("an uncertain restore became a successful baseline")
			}
			if _, err := c.Admit(ctx, id, cmd(holdrecord.CommandAbort), map[string]string{
				"restore_intent.2.lost_at":  "forged-later-fault",
				"restore_intent.999.forged": "not from the journal",
				"left.999":                  "not from a stop",
			}); err != nil {
				t.Fatal(err)
			}
			aborting, _ := journal(t, c, id)
			intent, _ := aborting.Latest(holdrecord.CommandAbort, holdrecord.StateIntent)
			if _, exists := intent.Inputs["restore_intent.999.forged"]; exists {
				t.Fatal("abort accepted forged restore evidence")
			}
			if _, exists := intent.Inputs["left.999"]; exists {
				t.Fatal("abort accepted a forged stop record")
			}
			for index, op := range unresolved.Ops {
				if op.State != holdrecord.StateIntent || (op.Command != restore && op.Command != restart) {
					continue
				}
				for key, value := range op.Inputs {
					if intent.Inputs[fmt.Sprintf("restore_intent.%d.%s", index, key)] != value {
						t.Fatalf("abort lost durable original evidence %d/%s", index, key)
					}
				}
			}
			if _, err := c.MoveRow(ctx, held.Gen, natsgrant.OperatorPhaseReleased, id, "abort unresolved source restore"); err != nil {
				t.Fatal(err)
			}
			if err := c.AppendDone(ctx, id, holdrecord.CommandAbort, nil); err != nil {
				t.Fatal(err)
			}
			ended, _ := journal(t, c, id)
			if ended.Complete || !holdrecord.UnresolvedRestore(ended.Ops) {
				t.Fatal("terminal abort certified recovery")
			}
		})
	}
}
