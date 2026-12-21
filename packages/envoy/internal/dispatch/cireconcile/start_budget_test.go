package cireconcile

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
)

// budgetClock is the pass's fake clock as the client's limit clock: the client's wait for room in
// the App's shared GraphQL time moves the fake by that wait, as pacedPassClock moves it by a pace's
// pause, so the wait and the rollup read's own pace run on one clock, as both run on the real clock
// in a deployment.
type budgetClock struct{ *clocktest.Fake }

func (c budgetClock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)
	return ctx.Err()
}

// The shared GraphQL time holds a query of 50 s sent 30 s before the pass, so the rollup read's
// first query waits in the client for room, then takes GitHub one second. The read paces its next
// query by GitHub's second, a wait of 5 s, and sends a second query. Fails where it paces by the
// whole call, the client's wait included: a wait of five times that
// call passes the read's 60-s share, which ends the read after its first query.
func TestARollupReadPacesByGitHubsTimeNotBySharedBudgetWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.restart()
	restarted := h.ciClock.Now()
	h.reconciler.Pace = 5 * time.Second
	h.reconciler.PassTimeout = Interval
	h.pacedBound()
	paced := h.bound.Now()
	h.reconciler.now = func() time.Time { return restarted.Add(Interval + h.bound.Now().Sub(paced)) }
	h.reconciler.GitHub = h.github.client(ratelimit.New(h.pool), githubapp.WithRateLimitClock(budgetClock{h.bound}))
	if _, err := h.pool.Exec(h.ctx, `insert into github_graphql_time (scope, sent_at, took) values ($1, $2, $3)`,
		githubapp.GraphQLScope, paced.Add(-30*time.Second), ratelimit.GraphQLBudget); err != nil {
		t.Fatalf("hold the shared GraphQL time: %v", err)
	}
	h.github.atGraphQL(func() { h.bound.Advance(time.Second) })
	for i := range UnreadPerPass {
		pull := head(int64(1000 + i))
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo.Add(time.Duration(i)*time.Minute))
	}

	from := h.github.count()
	h.pass()

	queried := len(h.github.sincePath(from, graphQLPath))
	t.Logf("the first pass sent GitHub %d GraphQL queries; the rollups line is %v", queried, startRollups(t, h))
	if queried < 2 {
		t.Errorf("the first pass sent GitHub %d GraphQL queries, want at least 2: the read's first query waited for the shared GraphQL time, then took GitHub 1s, and its next wait is 5s", queried)
	}
}

func TestARollupQueryCanceledInTheBudgetWaitIsNotCounted(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	fake := clocktest.New(harnessStart)
	h.reconciler.GitHub = h.github.client(ratelimit.New(h.pool), githubapp.WithRateLimitClock(budgetClock{fake}))
	if _, err := h.pool.Exec(h.ctx, `insert into github_graphql_time (scope, sent_at, took) values ($1, $2, $3)`,
		githubapp.GraphQLScope, fake.Now(), ratelimit.GraphQLBudget); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := fake.WithTimeout(h.ctx, time.Second)
	defer cancel()
	from := h.github.count()
	var c counts
	var read rollupRead
	batch := []rollupHead{{owner: "acme", name: "widgets", sha: "head"}}
	_, more := h.reconciler.queryRollups(ctx, "test-token", "", batch, &c, &read)
	sent := len(h.github.sincePath(from, graphQLPath))
	if ctx.Err() != context.DeadlineExceeded || more || sent != 0 || c.queries != 0 {
		t.Fatalf("the budget wait ended with %v, continue=%t, %d client queries and %d GitHub requests; want deadline, stop, and no query sent or counted",
			ctx.Err(), more, c.queries, sent)
	}
}
