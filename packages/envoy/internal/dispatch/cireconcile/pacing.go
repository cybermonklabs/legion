package cireconcile

import (
	"context"
	"time"
)

// RequestPace is the pause a pass leaves between the requests it sends GitHub: two a second, the
// pace the webhook redelivery sweep's own requests keep. A caller sets it on Pace; a test sets Pace
// to zero and waits for nothing. A pass reads from GitHub only the heads it takes up whose record
// does not carry them, and a process's first pass the carried heads its start read marks too
// (Pass, readStart): beside a listener that marks records a handful in a pass once a deployment
// has run this release, and up to some 200 in the first passes after it and in every pass beside a
// listener of the release before, which take up every open head in turn where the process knows
// which listener ran in the last hour, and end on their bound. The pace is a fixed pause rather
// than one spread over the pass's bound, so those passes leave the heads they did not reach to the
// passes after them rather than reading faster.
const RequestPace = 500 * time.Millisecond

func (r *Reconciler) pace(ctx context.Context, c *counts) {
	if r.Pace <= 0 || c.restRequests+c.runCalls+c.queries == 0 || !c.paced {
		return
	}
	_ = r.deadlineClock().Sleep(ctx, r.Pace)
}
