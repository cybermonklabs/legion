package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
)

// TestALateReadOfAnEarlierAttemptLeavesTheAttemptTheCIIntakeStored: the CI intake stores run 1040
// at attempt 2 from its delivery. A read of the run owed for attempt 1, which GitHub answered with
// attempt 1 still running before the delivery came, stores its answer after it. The row stays at
// attempt 2, since no write of a run moves its row back an attempt, a GitHub answer's included.
func TestALateReadOfAnEarlierAttemptLeavesTheAttemptTheCIIntakeStored(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newCIGitHub(t)
	github.answerRun(1040, ciRun(1040, 1, "in_progress", nil))
	second := ciPRChecksRun(1040, 2, false, false)
	second.Kind = DeliveryRunKindDeploy
	if err := upsertRun(withDeliveryID(ctx, "github."+testID(t)), pool, second, true); err != nil {
		t.Fatalf("store run 1040 at attempt 2 from its delivery: %v", err)
	}
	if _, reason, err := readDeliveryRun(ctx, clock.Real(), pool, github.newTestClient(), "acme", "widgets", "acme/widgets", DeliveryRunKindDeploy,
		settings.Production(), 1040, runObligation{attempt: new(int64(1))}); err != nil || reason != "" {
		t.Fatalf("the late read of run 1040's attempt 1: %q, %v; want it finished", reason, err)
	}
	stored, found, err := storedRun(ctx, pool, "acme/widgets", 1040)
	if err != nil || !found || stored.RunAttempt == nil || *stored.RunAttempt != 2 {
		t.Fatalf("run 1040 after the late read of attempt 1 = %+v (stored %t, %v), want it still at attempt 2", stored, found, err)
	}
}
