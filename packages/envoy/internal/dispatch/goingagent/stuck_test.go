package goingagent

import (
	"context"
	"fmt"
	"maps"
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
		return answer, clock.Sleep(ctx, 10*time.Millisecond)
	}
	agent := &Agent{Wire: wire, Clock: clock}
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

// TestARunWorksPastAnyTimeWithItsLeaseKept: a run that works a day on the agent's clock keeps its
// lease at each renewal and ends done, and its calls carry no deadline, so no time bounds a run
// on the real clock either. The first renewal the test reads after the day may name the leases
// the agent held before it held this run, so the test reads the three after it.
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
		return agentwire.RenewAnswer{}, clock.Sleep(ctx, 10*time.Millisecond)
	}
	wire.answer = func(ctx context.Context, _ agentwire.CallRequest) (agentwire.CallAnswer, error) {
		if deadline, bounded := ctx.Deadline(); bounded {
			t.Errorf("the run's call works under a deadline %v away; want none, as nothing bounds a run's time", time.Until(deadline).Round(time.Second))
		}
		clock.advance(24 * time.Hour)
		after.Store(true)
		select {
		case <-renewedAfter:
		case <-ctx.Done():
			return agentwire.CallAnswer{}, ctx.Err()
		case <-time.After(10 * time.Second):
			t.Error("the agent stopped renewing")
		}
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
	agent := &Agent{Wire: wire, Clock: clock}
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

type reclaimedRun struct {
	agent    *Agent
	clock    *fakeClock
	wire     *fakeWire
	release  chan struct{}
	second   chan struct{}
	renewals chan agentwire.RenewRequest
	done     chan error
	cancel   context.CancelFunc
}

func startReclaimedRun(t *testing.T) *reclaimedRun {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := &reclaimedRun{clock: newClock(), wire: &fakeWire{ended: make(chan agentwire.EndRequest, 4)}, release: make(chan struct{}),
		second: make(chan struct{}), renewals: make(chan agentwire.RenewRequest, 1024), done: make(chan error, 1), cancel: cancel}
	started, lost := make(chan struct{}), make(chan struct{})
	var claims atomic.Int32
	var reported atomic.Bool
	claimed := func(token string) agentwire.ClaimAnswer {
		return agentwire.ClaimAnswer{Run: &agentwire.ClaimedRun{ID: "run-reclaimed", LeaseToken: token, Rows: []agentwire.PlanRun{
			{PlanRow: agentwire.PlanRow{Plan: 1, Row: 0}, Tool: "dispatch_issue"}}}}
	}
	r.wire.claim = func(ctx context.Context) (agentwire.ClaimAnswer, error) {
		switch claims.Add(1) {
		case 1:
			return claimed("lease-a"), nil
		case 2:
			select {
			case <-lost:
				return claimed("lease-b"), nil
			case <-ctx.Done():
				return agentwire.ClaimAnswer{}, ctx.Err()
			}
		}
		return agentwire.ClaimAnswer{}, r.clock.Sleep(ctx, 10*time.Millisecond)
	}
	r.wire.answer = func(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		if request.LeaseToken == "lease-a" {
			close(started)
			<-r.release
			return agentwire.CallAnswer{Status: 200}, nil
		}
		select {
		case <-r.second:
		case <-ctx.Done():
		}
		return agentwire.CallAnswer{Status: 200}, ctx.Err()
	}
	r.wire.renew = func(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
		select {
		case r.renewals <- request:
		default:
		}
		var answer agentwire.RenewAnswer
		select {
		case <-started:
			if !reported.Swap(true) {
				answer.Lost = []string{"run-reclaimed"}
				defer close(lost)
			}
		default:
		}
		return answer, r.clock.Sleep(ctx, 10*time.Millisecond)
	}
	r.agent = &Agent{Wire: r.wire, Clock: r.clock}
	go func() { r.done <- r.agent.Run(ctx) }()
	return r
}

func (r *reclaimedRun) renewalWhere(t *testing.T, what string, holds func(agentwire.RenewRequest) bool) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case request := <-r.renewals:
			if holds(request) {
				return
			}
		case <-timeout:
			t.Fatalf("no renewal %s", what)
		}
	}
}

func (r *reclaimedRun) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	select {
	case <-r.release:
	default:
		close(r.release)
	}
	select {
	case <-r.second:
	default:
		close(r.second)
	}
	if err := <-r.done; err != nil {
		t.Errorf("Run = %v", err)
	}
}

func leaseOf(request agentwire.RenewRequest, token string) bool {
	return slices.ContainsFunc(request.Leases, func(held agentwire.Lease) bool {
		return held.Run == "run-reclaimed" && held.LeaseToken == token
	})
}

// TestAReclaimedRunKeepsTheGraceOfItsLostAttempt: a run the server reported lost while its attempt
// ignores its context, and that the agent claims again before that attempt's grace passed, leaves
// the lost attempt counted: once the new attempt has ended and stuckGrace has passed, the agent
// counts the lost one stuck.
func TestAReclaimedRunKeepsTheGraceOfItsLostAttempt(t *testing.T) {
	t.Parallel()
	r := startReclaimedRun(t)
	defer r.stop(t)
	r.renewalWhere(t, "holding the second attempt's lease", func(request agentwire.RenewRequest) bool { return leaseOf(request, "lease-b") })
	close(r.second)
	select {
	case end := <-r.wire.ended:
		if end.LeaseToken != "lease-b" || end.State != agentwire.StateDone {
			t.Fatalf("end = %+v, want the second attempt done", end)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second attempt did not end")
	}
	r.clock.advance(stuckGrace + time.Second)
	r.renewalWhere(t, "counting the lost attempt stuck", func(request agentwire.RenewRequest) bool { return request.Health.StuckGoroutines == 1 })
}

// TestALostAttemptThatReturnsLeavesTheNewAttemptsLease: the lost attempt of a run the agent claimed
// again, once it returns, forgets only itself: the renewals still hold the new attempt's lease.
func TestALostAttemptThatReturnsLeavesTheNewAttemptsLease(t *testing.T) {
	t.Parallel()
	r := startReclaimedRun(t)
	defer r.stop(t)
	r.renewalWhere(t, "holding the second attempt's lease", func(request agentwire.RenewRequest) bool { return leaseOf(request, "lease-b") })
	close(r.release)
	r.renewalWhere(t, "after the lost attempt returned", func(request agentwire.RenewRequest) bool {
		r.agent.mu.Lock()
		lostGone := !slices.ContainsFunc(slices.Collect(maps.Keys(r.agent.held)), func(at attempt) bool { return at.token == "lease-a" })
		r.agent.mu.Unlock()
		return lostGone
	})
	r.renewalWhere(t, "holding the second attempt's lease after the lost one returned", func(request agentwire.RenewRequest) bool { return leaseOf(request, "lease-b") })
}

// TestARefusedRunWhoseEndCallTakesItsFullTimeIsNotStuck: the server refuses a run, and the run's
// end call takes its full endTime, so the renewals after it come half a second later on the
// agent's clock. The run did not ignore its context, so the agent counts no stuck goroutine.
func TestARefusedRunWhoseEndCallTakesItsFullTimeIsNotStuck(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := newClock()
	const run = "run-slow-end"
	var claimed, refusing, advanced atomic.Bool
	calling := make(chan struct{})
	var calls sync.Once
	stuckAfter := make(chan int, 64)
	wire := &fakeWire{ended: make(chan agentwire.EndRequest)}
	wire.claim = func(context.Context) (agentwire.ClaimAnswer, error) {
		if claimed.Swap(true) {
			return agentwire.ClaimAnswer{}, nil
		}
		return agentwire.ClaimAnswer{Run: &agentwire.ClaimedRun{ID: run, LeaseToken: "lease-slow-end", Words: "close DEMO-1"}}, nil
	}
	wire.answer = func(ctx context.Context, _ agentwire.CallRequest) (agentwire.CallAnswer, error) {
		calls.Do(func() { close(calling) })
		<-ctx.Done()
		return agentwire.CallAnswer{}, ctx.Err()
	}
	wire.renew = func(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
		var answer agentwire.RenewAnswer
		if refusing.Load() && slices.ContainsFunc(request.Leases, func(held agentwire.Lease) bool { return held.Run == run }) {
			answer.Refused = []agentwire.RefusedRun{{Run: run}}
		}
		if advanced.Load() {
			select {
			case stuckAfter <- request.Health.StuckGoroutines:
			default:
			}
		}
		return answer, clock.Sleep(ctx, 10*time.Millisecond)
	}
	agent := &Agent{Wire: wire, Clock: clock}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	select {
	case <-calling:
	case <-time.After(10 * time.Second):
		t.Fatal("UNKNOWN: the run made no call, so no refusal could reach it")
	}
	refusing.Store(true)
	ending := time.After(10 * time.Second)
	for !slices.ContainsFunc(wire.seen(), func(e event) bool { return e.end != nil }) {
		select {
		case <-ending:
			t.Fatal("UNKNOWN: the refused run never called end")
		case <-time.After(10 * time.Millisecond):
		}
	}
	clock.advance(endTime + retryPause)
	advanced.Store(true)
	for range 3 {
		select {
		case stuck := <-stuckAfter:
			if stuck != 0 {
				t.Errorf("with the refused run's end call %s long, the agent counts %d stuck goroutines; want none", endTime, stuck)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the agent stopped renewing")
		}
	}
	<-wire.ended
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v", err)
	}
}
