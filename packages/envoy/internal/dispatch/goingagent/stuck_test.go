package goingagent

import (
	"context"
	"fmt"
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
	var claims, waiting atomic.Int32
	wire := &fakeWire{}
	wire.claim = func(context.Context) (agentwire.ClaimAnswer, error) {
		n := claims.Add(1)
		if n > stuckLimit {
			return agentwire.ClaimAnswer{}, nil
		}
		return agentwire.ClaimAnswer{Run: &agentwire.ClaimedRun{ID: fmt.Sprintf("run-stuck-%d", n), LeaseToken: "lease", Words: "close DEMO-1"}}, nil
	}
	wire.answer = func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
		if waiting.Add(1) == stuckLimit {
			clock.advance(time.Hour)
		}
		<-release
		return agentwire.CallAnswer{Status: 200}, nil
	}
	wire.renew = func(ctx context.Context, _ agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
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
}
