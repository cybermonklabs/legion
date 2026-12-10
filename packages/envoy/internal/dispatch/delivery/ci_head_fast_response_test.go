package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// A revision can commit before the KV read-request sender returns to the backfill.
// The successful first response must still leave the production backfill proof.
func TestABackfillResponseBeforeTheAskReturnsIsLogged(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(1302)
	now := time.Now().UTC()
	enrollCIHeads(t, rig.ctx, rig.pool, now.Add(-time.Minute), ciKeyOf(head))
	ask := func(_ context.Context, got CIHead, _ time.Time) error {
		if got != ciKeyOf(head) {
			t.Fatalf("asked for %+v, want %+v", got, ciKeyOf(head))
		}
		rig.publish(t, ciTestRevision(head, 1, nil))
		reader.next(t, ciRevisionApplied, "the response before the sender returns")
		return nil
	}
	backfill := NewCIHeadBackfill(rig.pool, nil, ask, nil, nil)
	asked, held := backfill.askIntake(rig.ctx, now)
	if asked != 1 || held != 0 {
		t.Fatalf("backfill asked %d and held %d, want one successful ask", asked, held)
	}
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)
	if lines := reader.lines(t, ciHeadBackfilledLine); len(lines) != 1 {
		t.Errorf("the successful first response logged %d %s lines, want one even when it commits before the sender returns: %v", len(lines), ciHeadBackfilledLine, lines)
	}
}
