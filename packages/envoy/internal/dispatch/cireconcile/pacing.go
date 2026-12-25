package cireconcile

import (
	"context"
	"time"
)

const RequestPace = 500 * time.Millisecond

const VerifyRequestPace = 200 * time.Millisecond

func (r *Reconciler) pace(ctx context.Context, c *counts) {
	if r.Pace <= 0 || c.restRequests+c.runCalls+c.queries == 0 || !c.paced {
		return
	}
	_ = r.deadlineClock().Sleep(ctx, r.Pace)
}

func (r *Reconciler) paceVerify(ctx context.Context, c *counts) {
	if c.paced || r.VerifyPace <= 0 {
		return
	}
	clock := r.deadlineClock()
	r.verifyPaceMu.Lock()
	now := clock.Now()
	start := r.verifyStartAt
	if start.Before(now) {
		start = now
	}
	r.verifyStartAt = start.Add(r.VerifyPace)
	r.verifyPaceMu.Unlock()
	if !start.After(now) {
		return
	}
	wait, cancel := clock.WithDeadline(ctx, start)
	<-wait.Done()
	cancel()
}
