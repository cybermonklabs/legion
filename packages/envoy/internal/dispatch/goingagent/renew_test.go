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
