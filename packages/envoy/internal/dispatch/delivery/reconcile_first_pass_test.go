//go:build testhooks

package delivery

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
)

func TestTheFirstPassReplaysAKeptPullHeadWithoutAReader(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = firstEventNumber
	oweEventCase(t, pool, "pull request merged", number)

	pass := NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).ReplayPullRequestsWithoutReader(true)
	pass.RunFirstPass(ctx, deliveryTestLeases(t, pool))

	if got := count(t, ctx, pool, `select count(*) from pull_request_heads where repo = $1 and number = $2 and state = 'merged'`, deliveryRepo, number); got != 1 {
		t.Fatalf("the first pass stored %d merged pull heads, want one", got)
	}
	if got := owedCount(t, ctx, pool); got != 1 {
		t.Fatalf("the first pass left %d envelopes for the reader, want one", got)
	}
}
