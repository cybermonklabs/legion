package delivery

//ci:reads packages/envoy/internal/intake/processor/testdata/settlement.golden.json TestTheProcessorsSettlementDecodesInTheWindow os.ReadFile of the settlement webhook intake's processor published (../../intake/processor/testdata)

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The settled checks envelope webhook intake's processor published, which its test writes
// (TestEveryReaderOfTheSettlementDecodesTheFieldsItReads in internal/intake/processor), decodes
// through the merge window's own decode of a settlement (decodeWindowSettlement) with every field
// that decode reads: its check runs, generation and snapshot, its failed and cancelled groups.
// WindowReconcile.readChecks reads a head's CI record (cistore.SummaryOf), not the envelope, so
// the envelope has no other reader here.
func TestTheProcessorsSettlementDecodesInTheWindow(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "intake", "processor", "testdata", "settlement.golden.json"))
	if err != nil {
		t.Fatalf("read the processor's settlement: %v", err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode the processor's settlement: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
		t.Fatalf("decode the settlement's payload: %v", err)
	}
	for _, read := range []string{"check_runs", "generation", "snapshot", "failed", "cancelled"} {
		if _, ok := fields[read]; !ok {
			t.Fatalf("the processor's settlement has no %s, which the window reads", read)
		}
	}
	settlement, err := decodeWindowSettlement(fields)
	if err != nil {
		t.Fatalf("the window does not decode the processor's settlement: %v", err)
	}
	want := []cistore.CheckRunRef{{Name: "Octocoders-linter", ID: 1000001, Conclusion: "success"}}
	if len(settlement.CheckRuns) != 1 || settlement.CheckRuns[0] != want[0] {
		t.Fatalf("the window read the check runs %+v, want %+v", settlement.CheckRuns, want)
	}
	var snapshot string
	if err := json.Unmarshal(fields["snapshot"], &snapshot); err != nil || snapshot == "" || settlement.Snapshot != snapshot {
		t.Fatalf("the window read the snapshot %q, want the payload's %q (%v)", settlement.Snapshot, snapshot, err)
	}
	if settlement.Generation != 0 || settlement.Failed.Count != 0 || settlement.Cancelled.Count != 0 {
		t.Fatalf("the window read generation %d, %d failed and %d cancelled, want 0, 0 and 0", settlement.Generation, settlement.Failed.Count, settlement.Cancelled.Count)
	}
}
