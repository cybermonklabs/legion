//go:build testhooks

package mergebot_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func (g *landingGitHub) sentCalls() []sentCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.sends)
}

// TestMergeBotSendsEachMergeAndSuccessPostWithinTheSendLimit lands a group whose units merge
// directly, and one whose second unit is a stack, with the store's send limit set to 10 seconds,
// less than the time left on the window's lease that the landing runs under. Each merge call and
// each merge-bot success post reaches GitHub on a context whose deadline is at most that limit
// after a time read inside the call.
//
// Fails where SendUnlessStopped runs a send on a context that the send limit does not bound, so that
// a sender whose record a stop read can still begin its call after the stop's bound has passed.
func TestMergeBotSendsEachMergeAndSuccessPostWithinTheSendLimit(t *testing.T) {
	const limit = 10 * time.Second
	for _, row := range []struct {
		name   string
		layers []int
		calls  []string
	}{
		{"direct merges", nil, []string{"success post on head-1", "merge #1", "success post on head-2", "merge #2",
			"success post on head-3", "merge #3", "success post on head-4", "merge #4"}},
		{"a stack merge", []int{2, 3}, []string{"success post on head-1", "merge #1", "success post on head-2",
			"success post on head-3", "merge-async #3", "success post on head-4", "merge #4"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t, row.layers...)
			r.b.Stagings = r.s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Limit: limit})
			for step := 0; step < 8 && !landed(t, r); step++ {
				r.landSteps(t, g, 1)
			}
			if !landed(t, r) {
				t.Fatalf("the staging did not land in 8 steps: merges=%v staging=%+v logs=%s", g.merges(), r.first(t), r.logs.String())
			}
			var calls []string
			for _, sent := range g.sentCalls() {
				calls = append(calls, sent.call)
				if !sent.bounded || sent.deadline.After(sent.at.Add(limit)) {
					t.Errorf("%s reached GitHub at %s on a context with deadline %s (bounded %t); want a deadline at most %s after the call",
						sent.call, sent.at.Format(time.RFC3339Nano), sent.deadline.Format(time.RFC3339Nano), sent.bounded, limit)
				}
			}
			for _, call := range row.calls {
				if !slices.Contains(calls, call) {
					t.Fatalf("the landing sent %v; want %v among them", calls, row.calls)
				}
			}
		})
	}
}
