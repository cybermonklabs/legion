package topology_test

import (
	"math/big"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/topology"
)

// The starting byte limit of ENVOY_MAILBOXES holds twice the copies of one session in ten, and the
// row states that fraction in its input. The breaks it catches are a limit below twice those copies,
// an input that waits for a number, and one that counts the copies of more sessions than the limit
// serves.
func TestTheMailboxLimitCoversTheFirstTenthOfTheSessions(t *testing.T) {
	t.Parallel()
	row := mailboxRow(t)
	if limit := row.Config().MaxBytes; limit != 20_000_000_000 {
		t.Fatalf("ENVOY_MAILBOXES starts at %d B, want 20,000,000,000", limit)
	}
	barriers := big.NewRat(294*92, 1)
	stock, missing := sizingBytes(row.Sizing)
	if want := new(big.Rat).Add(big.NewRat(9_000_000_000, 1), barriers); len(missing) != 0 || stock.Cmp(want) != 0 {
		t.Fatalf("the input holds %v B (missing %v), want the 9,000,000,000 B of a tenth of the sessions and the barriers, %s", stock, missing, want.FloatString(0))
	}
	if faults := limitFaults([]topology.Store{row}, nil, nil); len(faults) != 0 {
		t.Fatalf("the starting limit breaks the table's rule: %v", faults)
	}
	setMaxBytes(&row, 18_000_000_000)
	if faults := limitFaults([]topology.Store{row}, nil, nil); len(faults) != 1 {
		t.Fatalf("control: a limit without room for the barriers is named %v, want one fault", faults)
	}
}

// No row declares the control store, or captures its records, a mailbox fence or a family that no
// program writes, and the table keeps no room for a control store that no hub has held.
func TestNoRowCapturesTheControlRecordsOrAFamilyThatNobodyWrites(t *testing.T) {
	t.Parallel()
	for _, row := range topology.Declared() {
		if row.Name() == topology.ControlStream {
			t.Errorf("the table declares %s", row.Name())
		}
		for _, capture := range row.Config().Subjects {
			for _, family := range []string{
				"notifications.envoy.mailbox.fence.>", "notifications.envoy.control.>",
				"notifications.envoy.catchup.witness", "notifications.envoy.catchup.visibility",
				"notifications.envoy.context.>", "notifications.envoy.retire.*", "notifications.envoy.fanout.owner.>",
				"notifications.envoy.authority.>", "notifications.envoy.deadletter.r.*.*",
			} {
				if topology.SubjectsOverlap(capture, family) {
					t.Errorf("%s captures %s through %s", row.Name(), family, capture)
				}
			}
		}
	}
	if slices.ContainsFunc(topology.Retired(), func(stream topology.RetiredStream) bool { return stream.Name == topology.ControlStream }) {
		t.Errorf("the table keeps room for %s", topology.ControlStream)
	}
}
