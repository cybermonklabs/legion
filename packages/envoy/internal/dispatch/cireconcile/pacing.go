package cireconcile

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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

// VerifyRequestPace is the least time between the starts of two of the verify loop's REST requests
// for heads, across every answer it runs at once (Reconciler.VerifyPace, verifyStarts): a head's
// check runs, check suites and statuses, and the read of a held head's pull request by its number.
// A request starts as the GitHub client hands it to the network, after the client's own read of
// the shared rate limits, and the next request of a redirect the client follows starts again. The
// installation lookup and the token mint before them take no start; the client caches both. Five a
// second is 300 a minute, which at three requests a head is 100 heads a minute. The answers
// running at once (verifyAnswerConcurrency) bound how many requests are in flight, not how many
// start: at 281 ms a request, the fastest of six production check-run reads through Dispatch's
// proxy, Dispatch's own time in it, eight of them could start some 1,700 a minute, past the 900
// points a minute GitHub's secondary rate limit allows REST requests (a GET costs one), which every
// caller under the installation shares. The verify loop's 300 a minute and a pass's 120
// (RequestPace) come to 420, under that limit, and leave the rest to the installation's other
// callers. A caller sets it on VerifyPace; a test sets VerifyPace to zero and waits for nothing.
const VerifyRequestPace = 200 * time.Millisecond

// pace leaves the pause between REST requests GitHub asks a poller for (Reconciler.Pace) before
// each request but the first of c, so a read of one request takes no longer than that request. A
// count with no pace, the verify loop's, leaves none here: its requests wait for the loop's shared
// starts instead (paceVerify). A pass leaves it before each page of a listing of CI-results runs,
// each read of one and each listing of the jobs of one GitHub held queued past CIResultsQueueLimit
// as well (counts.runCalls, abandonedRun), a read sending its own requests one after another, and
// before each GraphQL query of the CI rollups a process's first pass reads (counts.queries,
// readRollups), each of which after the first waits the share of GitHub's GraphQL time the query
// before it leaves too (RollupGraphQLTimePerMinute).
func (r *Reconciler) pace(ctx context.Context, c *counts) {
	if r.Pace <= 0 || c.restRequests+c.runCalls+c.queries == 0 || !c.paced {
		return
	}
	_ = r.deadlineClock().Sleep(ctx, r.Pace)
}

// paceVerify waits, within ctx, for the verify loop's next start (Reconciler.VerifyPace), and
// answers ctx's error where ctx ended in the wait: each request takes the start VerifyPace after
// the one the request before it took, or now where that has passed, under verifyPaceMu, and waits
// until that moment on the clock pace sleeps on. So the starts of the requests of every answer the
// loop runs at once, its answers to read requests among them, are VerifyPace apart, whichever
// answer takes each, and a request leaves its wait at its start or a moment after it. The wait is
// for the moment itself (WithDeadline), not for a span read before it is armed, so a request whose
// wait is armed late still starts at its own moment and never at the next one's. A zero
// VerifyPace waits for nothing. A start whose request's context ended in the wait is not given
// back.
func (r *Reconciler) paceVerify(ctx context.Context) error {
	if r.VerifyPace <= 0 {
		return nil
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
		return nil
	}
	wait, cancel := clock.WithDeadline(ctx, start)
	<-wait.Done()
	cancel()
	return ctx.Err()
}

// verifyStarts is ctx with each REST request sent on it under a count the pass does not pace
// (counts.paced) waiting for the verify loop's next start (paceVerify) as the GitHub client hands
// it to the network, so the starts the loop spaces are the moments its requests reach GitHub,
// however long the client's own read of the shared rate limits before each takes, and the next
// request of a redirect the client follows takes a start too (githubapp.WithRequestStart). A
// request whose context ends in its wait is not sent. first, where not nil, runs once, after the
// first request's wait and before that request is sent. A count the pass paces waits by pace
// instead.
func (r *Reconciler) verifyStarts(ctx context.Context, c *counts, first func()) context.Context {
	if c.paced {
		return ctx
	}
	return githubapp.WithRequestStart(ctx, func(ctx context.Context) error {
		if err := r.paceVerify(ctx); err != nil {
			return err
		}
		if first != nil {
			first()
			first = nil
		}
		return nil
	})
}
