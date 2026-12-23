package cireconcile

import (
	"context"
	"time"
)

const RequestPace = 500 * time.Millisecond

func (r *Reconciler) pace(ctx context.Context, c *counts) {
	if r.Pace <= 0 || c.restRequests+c.runCalls+c.queries == 0 || !c.paced {
		return
	}
	_ = r.deadlineClock().Sleep(ctx, r.Pace)
}
