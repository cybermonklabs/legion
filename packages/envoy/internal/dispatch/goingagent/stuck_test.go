package goingagent

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
)

func TestTheAgentExitsOnceThreeRunsIgnoredTheirContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := newClock()
	release := make(chan struct{})
	var releasing sync.Once
	defer releasing.Do(func() { close(release) })
	firstGivenUp := make(chan struct{})
	var firstOnce sync.Once
	var claims, waiting atomic.Int32
	var mu sync.Mutex
	var renewals []agentwire.RenewRequest
	wire := &fakeWire{}
	wire.claim = func(ctx context.Context) (agentwire.ClaimAnswer, error) {
		n := claims.Add(1)
		if n > stuckLimit {
			return agentwire.ClaimAnswer{}, nil
		}
		if n > 1 {
			select {
			case <-firstGivenUp:
			case <-ctx.Done():
				return agentwire.ClaimAnswer{}, ctx.Err()
			}
		}
		return agentwire.ClaimAnswer{Run: &agentwire.ClaimedRun{ID: fmt.Sprintf("run-stuck-%d", n), LeaseToken: fmt.Sprintf("lease-%d", n), Words: "close DEMO-1"}}, nil
	}
	wire.answer = func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
		if n := waiting.Add(1); n == 1 || n == stuckLimit {
			clock.advance(time.Hour)
		}
		<-release
		return agentwire.CallAnswer{Status: 200}, nil
	}
	wire.renew = func(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
		mu.Lock()
		renewals = append(renewals, request)
		mu.Unlock()
		if len(request.GivenUp) != 0 {
			firstOnce.Do(func() { close(firstGivenUp) })
		}
		return agentwire.RenewAnswer{}, pauseFor(ctx, 10*time.Millisecond)
	}
	agent := &Agent{Wire: wire, Now: clock.Now}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	select {
	case err := <-done:
		if err != nil || !agent.Stuck() {
			t.Errorf("Run = %v and Stuck = %t, want the agent to give up its stuck goroutines", err, agent.Stuck())
		}
	case <-time.After(10 * time.Second):
		t.Error("the agent kept running with three runs that ignored their context")
		cancel()
		releasing.Do(func() { close(release) })
		<-done
	}
	mu.Lock()
	defer mu.Unlock()
	for n := 1; n <= stuckLimit; n++ {
		lease := agentwire.Lease{Run: fmt.Sprintf("run-stuck-%d", n), LeaseToken: fmt.Sprintf("lease-%d", n)}
		renewed, givenUp := -1, -1
		for at, request := range renewals {
			if slices.Contains(request.Leases, lease) {
				if givenUp >= 0 {
					t.Errorf("renewal %d renews %s, which renewal %d gave up", at, lease.Run, givenUp)
				}
				renewed = at
			}
			if slices.Contains(request.GivenUp, lease) {
				if givenUp >= 0 {
					t.Errorf("renewals %d and %d both give up %s, want it named once", givenUp, at, lease.Run)
				}
				givenUp = at
			}
		}
		if givenUp < 0 {
			t.Errorf("no renewal of %d gives up %s, want the server told that its lease is given up", len(renewals), lease.Run)
		}
		if n == 1 && renewed < 0 {
			t.Errorf("no renewal renews %s before the agent gives it up", lease.Run)
		}
	}
	if len(renewals) == 0 || len(renewals[len(renewals)-1].GivenUp) == 0 {
		t.Errorf("the last renewal before the exit gives up no lease, want the leases of the runs that ignored their context")
	}
}
