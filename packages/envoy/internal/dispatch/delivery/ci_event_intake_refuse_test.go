package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// A delivery copied with a different message ID remains a duplicate by source_event_id.
// Without the source-event claim the older failure makes the repaired run unresolved.
func TestAnOlderDeliveryCopiedOntoTheLaneIsRefusedAsADuplicate(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	item := ciEnvelope(contracts.GithubCheckRun, "delivery-older", checkRunBody(970, "failure"))
	older := r.publish(item)
	read := r.publish(runRepair(970, "success", time.Now().UTC().Truncate(time.Microsecond), r.streamEpoch(), older))
	r.start()
	r.awaitAckFloor(read)
	before := r.readRun(970)
	if before.conclusion != "success" || before.unresolved {
		t.Fatalf("after the delivery and read: %+v; want resolved success", before)
	}
	copied := r.publishWithID(item, "different-message-id")
	r.awaitAckFloor(copied)
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="duplicate"`); got != "1" {
		t.Errorf("duplicate count = %q, want 1", got)
	}
	after := r.readRun(970)
	if after.conclusion != "success" || after.unresolved || after.streamSeq != before.streamSeq || after.delivery != before.delivery {
		t.Errorf("after duplicate: %+v; want unchanged %+v", after, before)
	}
	if parked := r.parkedCount(""); parked != 0 {
		t.Errorf("parked rows = %d, want none", parked)
	}
}
