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

func TestTheAgentExitsOnceThreeStoppedRunsIgnoredTheirContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := newClock()
	release := make(chan struct{})
	var releasing sync.Once
	defer releasing.Do(func() { close(release) })
	var claims, waiting atomic.Int32
	all := make(chan struct{})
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
			close(all)
		}
		<-release
		return agentwire.CallAnswer{Status: 200}, nil
	}
	var stopping atomic.Bool
	wire.renew = func(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
		var answer agentwire.RenewAnswer
		if stopping.Load() {
			for _, lease := range request.Leases {
				answer.Stopped = append(answer.Stopped, lease.Run)
			}
		}
		return answer, pauseFor(ctx, 10*time.Millisecond)
	}
	agent := &Agent{Wire: wire, Now: clock.Now}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	select {
	case <-all:
	case <-time.After(10 * time.Second):
		t.Fatal("the three runs did not start")
	}
	clock.advance(time.Hour)
	select {
	case <-done:
		t.Fatal("the agent gave up on runs that worked, which no time limit bounds")
	case <-time.After(3 * retryPause):
	}
	stopping.Store(true)
	time.Sleep(3 * retryPause)
	if agent.Stuck() {
		t.Error("the agent gave up on stopped runs before their grace passed")
	}
	clock.advance(stuckGrace + time.Second)
	select {
	case err := <-done:
		if err != nil || !agent.Stuck() {
			t.Errorf("Run = %v and Stuck = %t, want the agent to give up its stuck goroutines", err, agent.Stuck())
		}
	case <-time.After(10 * time.Second):
		t.Error("the agent kept running with three stopped runs that ignored their context")
		cancel()
		releasing.Do(func() { close(release) })
		<-done
	}
}

func TestARunWorksPastAnyTimeWithItsLeaseKept(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := newClock()
	const run = "run-long"
	var claimed atomic.Bool
	var after atomic.Bool
	renewedAfter := make(chan bool, 64)
	wire := &fakeWire{ended: make(chan agentwire.EndRequest, 4)}
	wire.claim = func(context.Context) (agentwire.ClaimAnswer, error) {
		if claimed.Swap(true) {
			return agentwire.ClaimAnswer{}, nil
		}
		return agentwire.ClaimAnswer{Run: &agentwire.ClaimedRun{ID: run, LeaseToken: "lease-long", Rows: []agentwire.PlanRun{
			{PlanRow: agentwire.PlanRow{Plan: 1, Row: 0}, Tool: "dispatch_issue"}}}}, nil
	}
	wire.renew = func(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
		if after.Load() {
			select {
			case renewedAfter <- slices.ContainsFunc(request.Leases, func(held agentwire.Lease) bool { return held.Run == run }):
			default:
			}
		}
		return agentwire.RenewAnswer{}, pauseFor(ctx, 10*time.Millisecond)
	}
	wire.answer = func(ctx context.Context, _ agentwire.CallRequest) (agentwire.CallAnswer, error) {
		clock.advance(24 * time.Hour)
		after.Store(true)
		for range 3 {
			select {
			case held := <-renewedAfter:
				if !held {
					t.Error("a renewal a day into the run left out its lease")
				}
			case <-ctx.Done():
				return agentwire.CallAnswer{}, ctx.Err()
			case <-time.After(10 * time.Second):
				t.Error("the agent stopped renewing")
			}
		}
		return agentwire.CallAnswer{Status: 200}, ctx.Err()
	}
	agent := &Agent{Wire: wire, Now: clock.Now}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	select {
	case end := <-wire.ended:
		if end.Run != run || end.State != agentwire.StateDone {
			t.Errorf("end = %+v, want %s done", end, run)
		}
	case <-time.After(10 * time.Second):
		t.Error("the run that worked a day did not end done")
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v", err)
	}
	if agent.Stuck() {
		t.Error("the agent gave up a run that worked")
	}
}
