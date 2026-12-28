package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

func TestTheCIIntakeGivesUpAMessageRefusedAsAReceipt(t *testing.T) {
	t.Parallel()
	if got := ciAckOutcome(cievents.Result{Refused: cievents.RefusedReceipt}); got != eventline.AckGiveUp {
		t.Errorf("the outcome of a message refused as a receipt = %q, want %q", got, eventline.AckGiveUp)
	}
}
