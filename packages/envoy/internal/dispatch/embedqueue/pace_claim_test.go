package embedqueue

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAClaimIsRenewedThroughThePacesWaitAtItsSlowest(t *testing.T) {
	t.Parallel()
	for _, late := range []time.Duration{0, renewClaimInterval / 2, latestWait} {
		t.Run(fmt.Sprintf("the wait starts %v after the last renewal", late), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				inner := &fakeEmbedder{}
				requireRenewedThroughThePacesWait(t, Deps{Embedder: inner}.Paced(), retry.MaxDelay, late)
				if len(inner.calls) != 2 {
					t.Errorf("the embedder got %d calls, want 2", len(inner.calls))
				}
			})
		})
	}
}

const latestWait = claimWindow - callBound - callSlack - 100*time.Millisecond

func TestACallThePaceHeldRenewsItsClaimAsItGoesOut(t *testing.T) {
	t.Parallel()
	needed := claimWindow - callBound - callSlack
	end := renewClaimInterval - 100*time.Millisecond
	steps := embed.NewRateLimitedEmbedder(&fakeEmbedder{}, clock.Real())
	for steps.Interval() <= end-needed {
		steps.BackOff()
	}
	held := steps.Interval()
	synctest.Test(t, func(t *testing.T) {
		requireRenewedThroughThePacesWait(t, Deps{Embedder: &fakeEmbedder{}}.Paced(), held, end-held)
	})
}

func TestAWrappedEmbedderIsStillPaced(t *testing.T) {
	t.Parallel()
	paced := func(deps Deps, inner embed.Embedder) (Deps, *passThrough) {
		wrapper := &passThrough{Embedder: inner}
		deps.Embedder = wrapper
		return deps.Paced(), wrapper
	}
	t.Run("the pace's wait renews the claim", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			deps, wrapper := paced(Deps{}, &fakeEmbedder{})
			requireRenewedThroughThePacesWait(t, deps, retry.MaxDelay, latestWait)
			if wrapper.calls != 2 {
				t.Errorf("the wrapper saw %d calls, want 2", wrapper.calls)
			}
		})
	})
	t.Run("a canary that meets an outage backs the pace off", func(t *testing.T) {
		database := storetest.Open(t)
		seedIssue(t, database, "WRAP", "WRAP-1", "Title of WRAP-1")
		queueClock := newQueueClock(t, database)
		deps, wrapper := paced(Deps{Store: database, Clock: queueClock}, &fakeEmbedder{err: simulatedOutage{}})
		pace := deps.pace.Interval()
		succeeded, failed, blocked, throttled, err := processBatchOnQueueClock(t, queueClock, nil, deps)
		if err != nil || succeeded != 0 || failed != 1 || blocked || throttled {
			t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want 0, 1, not blocked, not throttled", succeeded, failed, blocked, throttled, err)
		}
		if wrapper.calls != 2 {
			t.Errorf("the wrapper saw %d calls, want 2", wrapper.calls)
		}
		if got := deps.pace.Interval(); got != 2*pace {
			t.Errorf("the canary's outage left the pace at %v, want it backed off from %v to %v", got, pace, 2*pace)
		}
	})
}

func requireRenewedThroughThePacesWait(t *testing.T, deps Deps, interval, late time.Duration) {
	t.Helper()
	ctx := context.Background()
	backOffPace(t, deps, interval)
	started := time.Now()
	renewal := newClaimRenewal(deps, []pendingRow{{kind: "issue", id: "pace", text: "second"}}, started.Add(-late))
	claimed := []time.Time{renewal.last}
	renewal.extend = func(context.Context, []pendingRow) error {
		claimed = append(claimed, time.Now())
		return nil
	}
	if _, err := deps.embedDocuments(ctx, []string{"second"}, renewal); err != nil {
		t.Fatalf("second call: %v", err)
	}
	called := time.Now()
	if waited := called.Sub(started); waited != interval {
		t.Fatalf("the second call went out after %v; want after the pace's %v", waited, interval)
	}
	for i, until := range append(claimed[1:], called) {
		bound := renewClaimInterval
		if i == len(claimed)-1 {
			bound = claimWindow - callBound - callSlack
		}
		if gap := until.Sub(claimed[i]); gap > bound {
			t.Errorf("the claim renewed at %v was next renewed or sent at %v, %v later: past %v; renewals at %v",
				claimed[i].Sub(started), until.Sub(started), gap, bound, offsets(claimed, started))
		}
	}
}

func backOffPace(t *testing.T, deps Deps, interval time.Duration) {
	t.Helper()
	if _, err := deps.embedDocuments(context.Background(), []string{"first"}, nil); err != nil {
		t.Fatalf("first call: %v", err)
	}
	for deps.pace.Interval() < interval {
		deps.pace.BackOff()
	}
	if got := deps.pace.Interval(); got != interval {
		t.Fatalf("the pace holds a call %v, want %v", got, interval)
	}
}

func TestAWaitWhoseRenewalsAreSlowStillEnds(t *testing.T) {
	t.Parallel()
	for _, took := range []time.Duration{renewClaimInterval + time.Second, renewClaimInterval - time.Second} {
		t.Run(fmt.Sprintf("each renewal takes %v", took), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
				defer cancel()
				started := time.Now()
				renewal := newClaimRenewal(Deps{}, []pendingRow{{kind: "issue", id: "slow", text: "slow"}}, started.Add(-renewClaimInterval))
				renewed := []time.Time{renewal.last}
				renewal.extend = func(context.Context, []pendingRow) error {
					renewed = append(renewed, time.Now())
					time.Sleep(took)
					return nil
				}
				waitOutDebt(ctx, clock.Real(), 3*renewClaimInterval, renewal)
				ended := time.Now()
				if err := ctx.Err(); err != nil {
					t.Fatalf("the wait ended only with its context (%v), after %v and %d renewals; want it to end by itself", err, ended.Sub(started), len(renewed)-1)
				}
				for i, until := range append(renewed[1:], ended) {
					if gap := until.Sub(renewed[i]); gap > max(took, renewClaimInterval) {
						t.Errorf("the claim renewed at %v was next renewed or the wait returned at %v, %v later: want at most %v; renewals at %v", renewed[i].Sub(started), until.Sub(started), gap, max(took, renewClaimInterval), offsets(renewed, started))
					}
				}
			})
		})
	}
}

type passThrough struct {
	embed.Embedder
	calls int
}

func (p *passThrough) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	p.calls++
	return p.Embedder.Embed(ctx, texts, inputType)
}

type simulatedOutage struct{}

func (simulatedOutage) Error() string { return "simulated: the model service failed" }
func (simulatedOutage) Outage() bool  { return true }

func offsets(times []time.Time, start time.Time) []time.Duration {
	distances := make([]time.Duration, len(times))
	for i, at := range times {
		distances[i] = at.Sub(start)
	}
	return distances
}
