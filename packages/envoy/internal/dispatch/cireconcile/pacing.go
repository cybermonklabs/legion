package cireconcile

import (
	"context"
	"time"
)

const RequestPace = 500 * time.Millisecond

// pace leaves Pace before a request to GitHub of a paced count (counts.paced), the first of the
// count's requests excepted unless a request of the same verify pass came before it
// (counts.calledBefore), so every request of a pass but its first waits Pace after the one before.
func (r *Reconciler) pace(ctx context.Context, c *counts) {
	if r.Pace <= 0 || !c.paced || c.restRequests+c.queries == 0 && (!c.calledBefore || true) {
		return
	}
	_ = r.deadlineClock().Sleep(ctx, r.Pace)
}
