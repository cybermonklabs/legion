package delivery

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// limitedClient uses the same signed App client and shared ledger as delivery's other integration
// tests. The optional handler answers only the requests whose backlog the test controls; every
// other request goes through the repair fixture. Both workflows use its one installation.
func (h *repairRig) limitedClient(handle func(http.ResponseWriter, *http.Request) bool) *ratelimit.Store {
	h.t.Helper()
	limits := ratelimit.New(h.pool)
	h.github.client = newAppClient(h.t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if handle != nil && handle(w, r) {
			return
		}
		h.github.serve(w, r)
	}}, githubapp.WithLimits(limits))
	h.useClient(h.github.client)
	return limits
}

// repairDeadlineClock moves through each requested pause, as pacedPassClock in cireconcile does.
// At the independently expected minute it observes the repair context before doing anything else.
// If that context is still live, it cancels only the test's pass so the missing production bound
// produces an assertion failure, not a wait for the test binary's timeout. A correctly bounded
// repair has already ended its own context and needs no cancellation from this checkpoint.
type repairDeadlineClock struct {
	*clocktest.Fake
	cutoff  time.Time
	stop    context.CancelFunc
	reached bool
	atBound error
}

func (c *repairDeadlineClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	if !c.reached && !c.Now().Before(c.cutoff) {
		c.reached, c.atBound = true, ctx.Err()
		if c.atBound == nil {
			c.stop()
		}
	}
	return ctx.Err()
}

func (h *repairRig) passAtRepairBound() *repairDeadlineClock {
	h.t.Helper()
	const expectedShare = 5
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	paced := &repairDeadlineClock{Fake: h.waits, cutoff: h.waits.Now().Add(ReconcileInterval / expectedShare), stop: cancel}
	h.reconciler.clock = clocktest.WithNow(paced, h.moments.Now)
	// The zero deadline is production's: the repair arms its own bound on paced, which moves only
	// through the pass's own pauses, in place of the rig's unbounded repair (useClient).
	h.reconciler.ciResultsDeadline = clock.Deadline{}
	h.lastSent = h.github.count()
	h.reconciler.runOnce(ctx)
	h.attempts = h.recorder.take()
	return paced
}

func requireRecordedDeployRun(t *testing.T, h *repairRig, id int64, want int) {
	t.Helper()
	var count int
	if err := h.pool.QueryRow(h.ctx, `select count(*) from delivery_runs where repo = $1 and run_id = $2 and kind = 'deploy'`, deliveryRepo, id).Scan(&count); err != nil {
		t.Fatalf("read deploy run %d: %v", id, err)
	}
	if count != want {
		t.Fatalf("the pass recorded %d rows of deploy run %d, want %d", count, id, want)
	}
}
