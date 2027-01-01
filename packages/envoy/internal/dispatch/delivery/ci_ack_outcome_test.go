package delivery

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
)

// A message the CI intake will never apply ends in a give-up, and every other committed message in
// an acknowledgement, which the delivery count takes.
func TestTheCIIntakeGivesUpOnlyTheMessagesItWillNeverApply(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		result cievents.Result
		want   eventline.AckOutcome
	}{
		{"applied", cievents.Result{}, eventline.AckAck},
		{"parked for a missing handler", cievents.Result{Parked: cievents.ParkedNoHandler}, eventline.AckAck},
		{"parked for a lock conflict", cievents.Result{Parked: cievents.ParkedLockConflict}, eventline.AckAck},
		{"refused as a duplicate", cievents.Result{Refused: cievents.RefusedDuplicate}, eventline.AckAck},
		{"parked poison", cievents.Result{Parked: cievents.ParkedPoison}, eventline.AckGiveUp},
		{"parked undecodable", cievents.Result{Parked: cievents.ParkedUndecodable}, eventline.AckGiveUp},
		{"refused for its subject", cievents.Result{Refused: cievents.RefusedSubject}, eventline.AckGiveUp},
		{"refused as a receipt", cievents.Result{Refused: cievents.RefusedReceipt}, eventline.AckGiveUp},
	} {
		if got := ciAckOutcome(row.result); got != row.want {
			t.Errorf("%s: outcome %q, want %q", row.name, got, row.want)
		}
	}
}
