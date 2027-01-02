package goingagent

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestARefusedRenewalStopsItsRunForTheLostSource(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const run, lease = "run-refused", "lease-refused"
	lost := &agentwire.Error{Code: apicode.AgentGrantEnded.FrameName(), Message: "the person can no longer see what this run read", Reason: "SOURCE_LOST"}
	var claimed atomic.Bool
	var mu sync.Mutex
	listed := 0
	renewed := make(chan struct{}, 64)
	wire := &fakeWire{ended: make(chan agentwire.EndRequest, 4)}
	wire.claim = func(context.Context) (agentwire.ClaimAnswer, error) {
		if claimed.Swap(true) {
			return agentwire.ClaimAnswer{}, nil
		}
		return agentwire.ClaimAnswer{Run: &agentwire.ClaimedRun{ID: run, LeaseToken: lease, Words: "close DEMO-1", Person: "person@example.com"}}, nil
	}
	wire.answer = func(ctx context.Context, _ agentwire.CallRequest) (agentwire.CallAnswer, error) {
		<-ctx.Done()
		return agentwire.CallAnswer{}, ctx.Err()
	}
	wire.renew = func(_ context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
		defer func() { renewed <- struct{}{} }()
		if slices.ContainsFunc(request.Leases, func(held agentwire.Lease) bool { return held.Run == run }) {
			mu.Lock()
			listed++
			mu.Unlock()
			return agentwire.RenewAnswer{Refused: []agentwire.RefusedRun{{Run: run, Error: lost}}}, nil
		}
		return agentwire.RenewAnswer{}, nil
	}
	agent := &Agent{Wire: wire}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	select {
	case end := <-wire.ended:
		if end.Run != run || end.LeaseToken != lease || end.State != agentwire.StateStopped || end.Reason != "SOURCE_LOST" {
			t.Errorf("end = %+v, want %s stopped for SOURCE_LOST", end, run)
		}
	case <-time.After(10 * time.Second):
		t.Error("the refused run did not end")
	}
	for range 3 {
		select {
		case <-renewed:
		case <-time.After(10 * time.Second):
			t.Error("the agent stopped renewing")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if listed != 1 {
		t.Errorf("the refused run was renewed %d times, want once", listed)
	}
	if agent.Stuck() {
		t.Error("the agent gave up its goroutines")
	}
}

type stillClock struct {
	*fakeClock
}

func (stillClock) Sleep(ctx context.Context, _ time.Duration) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestAStopReachesARunClaimedWhileARenewalWaits: the agent claims a run while its renewal, which
// names no run, waits at the server. The next renewal names the run at once, whether the woken
// renewal ends with its error, as over the network, or with the empty answer the server gives when
// the request ends, so a stop of the run reaches it within a second, as sections 4 and 5 of the
// design ask. The agent's clock never moves, so any pause before the next renewal shows.
func TestAStopReachesARunClaimedWhileARenewalWaits(t *testing.T) {
	t.Parallel()
	for _, answered := range []bool{false, true} {
		t.Run(map[bool]string{false: "the woken renewal fails", true: "the woken renewal answers"}[answered], func(t *testing.T) {
			stopReachesAClaimedRun(t, answered)
		})
	}
}

func stopReachesAClaimedRun(t *testing.T, answered bool) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const run, lease, serverWait = "run-stopped", "lease-stopped", 10 * time.Second
	waiting, stopping, calling, ended := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan time.Time, 1)
	var waits, calls sync.Once
	var claimed atomic.Bool
	wire := &fakeWire{}
	wire.renew = func(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
		stopped := stopping
		if !slices.ContainsFunc(request.Leases, func(held agentwire.Lease) bool { return held.Run == run }) {
			waits.Do(func() { close(waiting) })
			stopped = nil
		}
		select {
		case <-stopped:
			return agentwire.RenewAnswer{Stopped: []string{run}}, nil
		case <-ctx.Done():
			if answered {
				return agentwire.RenewAnswer{}, nil
			}
			return agentwire.RenewAnswer{}, ctx.Err()
		case <-time.After(serverWait):
			return agentwire.RenewAnswer{}, nil
		}
	}
	wire.claim = func(ctx context.Context) (agentwire.ClaimAnswer, error) {
		select {
		case <-waiting:
		case <-ctx.Done():
			return agentwire.ClaimAnswer{}, ctx.Err()
		}
		if claimed.Swap(true) {
			return agentwire.ClaimAnswer{}, nil
		}
		return agentwire.ClaimAnswer{Run: &agentwire.ClaimedRun{ID: run, LeaseToken: lease, Words: "close DEMO-1", Person: "person@example.com"}}, nil
	}
	wire.answer = func(ctx context.Context, _ agentwire.CallRequest) (agentwire.CallAnswer, error) {
		calls.Do(func() { close(calling) })
		<-ctx.Done()
		select {
		case ended <- time.Now():
		default:
		}
		return agentwire.CallAnswer{}, ctx.Err()
	}
	agent := &Agent{Wire: wire, Clock: stillClock{newClock()}}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	select {
	case <-calling:
	case <-time.After(serverWait):
		t.Fatal("UNKNOWN: the claimed run made no call, so no stop could reach it")
	}
	stoppedAt := time.Now()
	close(stopping)
	select {
	case at := <-ended:
		if took := at.Sub(stoppedAt); took > time.Second {
			t.Errorf("the stop reached the run after %s, want within 1s", took.Round(time.Millisecond))
		}
	case <-time.After(serverWait + 5*time.Second):
		t.Error("the stop never reached the run")
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v", err)
	}
	if agent.Stuck() {
		t.Error("the agent gave up its goroutines")
	}
}
