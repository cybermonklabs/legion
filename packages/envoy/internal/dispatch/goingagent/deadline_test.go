package goingagent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

type heldCalls struct {
	agent    *Agent
	clock    *fakeClock
	arrived  chan struct{}
	release  chan struct{}
	renewals chan agentwire.RenewRequest
	stopped  chan struct{}
	contexts []context.Context
	written  chan error
	runs     []string

	releasing sync.Once
}

func (h *heldCalls) answer() { h.releasing.Do(func() { close(h.release) }) }

type callKind struct {
	name     string
	deadline time.Duration
	write    func(ctx context.Context, w *Work) error
}

var callKinds = []callKind{
	{"a plan's words", changeplan.WriteTime, func(ctx context.Context, w *Work) error {
		_, err := w.Write(ctx, "Write a title.", "the export page")
		return err
	}},
	{"an answer's streamed words", going.ProseTime, func(ctx context.Context, w *Work) error {
		_, err := w.Question().Write(ctx, "Answer the question.", "How many issues are open?", func(string) error { return nil })
		return err
	}},
}

func holdCalls(t *testing.T, kind callKind, runs int) *heldCalls {
	t.Helper()
	h := &heldCalls{clock: newClock(), arrived: make(chan struct{}, runs), release: make(chan struct{}),
		renewals: make(chan agentwire.RenewRequest, 1024), stopped: make(chan struct{}), written: make(chan error, runs)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case h.arrived <- struct{}{}:
		default:
		}
		select {
		case <-h.release:
		case <-r.Context().Done():
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"the test model answers no request"}}`))
	}))
	t.Cleanup(func() {
		h.answer()
		server.Close()
	})
	model := agentloop.Model{
		Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: server.URL,
			Token: func(context.Context) (string, error) { return "test-key", nil }},
		ID: "claude-test", Effort: "off",
	}
	pace := modelpace.New(modelpace.Config{}).Join(modelpace.Share{
		Deployment: modelpace.Deployment{Kind: "anthropic", Host: "127.0.0.1", Name: "claude-test"}, TokensPerMinute: 1_000_000})
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: model, Pace: pace})
	if err != nil {
		t.Fatal(err)
	}
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		if request.Kind == agentwire.KindGrant && request.Prose {
			return agentwire.CallAnswer{Status: 200, Bound: &agentwire.ProseBound{OutputTokens: 4000, Effort: "low"}}, nil
		}
		return agentwire.CallAnswer{Status: 200}, nil
	}
	wire.renew = func(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
		select {
		case h.renewals <- request:
		default:
		}
		return agentwire.RenewAnswer{}, h.clock.Sleep(ctx, 10*time.Millisecond)
	}
	h.agent = &Agent{Wire: wire, Writer: &changeplan.Writer{Model: model, Pace: pace}, Proser: answerer, Clock: h.clock}
	ctx, cancel := context.WithCancel(t.Context())
	for n := range runs {
		run := fmt.Sprintf("run-held-%d", n)
		h.runs = append(h.runs, run)
		work, stop := context.WithCancelCause(ctx)
		h.contexts = append(h.contexts, work)
		h.agent.hold(run, "lease-"+run, stop)
		go func() {
			h.written <- kind.write(work, NewWork(h.agent, agentwire.ClaimedRun{ID: run, LeaseToken: "lease-" + run}))
		}()
	}
	for range runs {
		select {
		case <-h.arrived:
		case <-time.After(10 * time.Second):
			t.Fatal("a model call did not reach the model")
		}
	}
	var stopping sync.Once
	renewing := make(chan struct{})
	go func() {
		defer close(renewing)
		h.agent.renewals(ctx, func() { stopping.Do(func() { close(h.stopped) }) })
	}()
	t.Cleanup(func() {
		cancel()
		h.answer()
		<-renewing
		for range runs {
			<-h.written
		}
	})
	return h
}

func (h *heldCalls) renewal(t *testing.T, what string, holds func(agentwire.RenewRequest) bool) agentwire.RenewRequest {
	t.Helper()
	return renewalOf(t, h.renewals, what, holds)
}

func (h *heldCalls) freshRenewal(t *testing.T, what string, holds func(agentwire.RenewRequest) bool) agentwire.RenewRequest {
	t.Helper()
	return freshRenewalOf(t, h.renewals, what, holds)
}

func renewalOf(t *testing.T, renewals <-chan agentwire.RenewRequest, what string, holds func(agentwire.RenewRequest) bool) agentwire.RenewRequest {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case request := <-renewals:
			if holds(request) {
				return request
			}
		case <-timeout:
			t.Fatalf("no renewal %s", what)
		}
	}
}

func freshRenewalOf(t *testing.T, renewals <-chan agentwire.RenewRequest, what string, holds func(agentwire.RenewRequest) bool) agentwire.RenewRequest {
	t.Helper()
	for len(renewals) > 0 {
		<-renewals
	}
	renewalOf(t, renewals, what, func(agentwire.RenewRequest) bool { return true })
	return renewalOf(t, renewals, what, holds)
}

func (h *heldCalls) renews(request agentwire.RenewRequest) bool {
	return len(request.Leases) == len(h.runs) && !slices.ContainsFunc(h.runs, func(run string) bool {
		return !slices.ContainsFunc(request.Leases, func(lease agentwire.Lease) bool { return lease.Run == run && lease.LeaseToken == "lease-"+run })
	})
}

// TestAModelCallPastItsDeadlineAndItsGraceGivesUpItsLease: three runs' model calls that have not
// returned stuckGrace past the deadline each call has keep their leases until then. Past it, the
// agent gives up each lease to the server, counts each goroutine stuck, ends each run's context,
// and at three stops.
func TestAModelCallPastItsDeadlineAndItsGraceGivesUpItsLease(t *testing.T) {
	t.Parallel()
	for _, kind := range callKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			h := holdCalls(t, kind, stuckLimit)
			h.renewal(t, "holding each run's lease", h.renews)
			h.clock.advance(kind.deadline + stuckGrace - time.Second)
			h.freshRenewal(t, "holding each lease inside the grace", func(request agentwire.RenewRequest) bool {
				return h.renews(request) && request.Health.StuckGoroutines == 0
			})
			h.clock.advance(2 * time.Second)
			select {
			case <-h.stopped:
			case <-time.After(10 * time.Second):
				t.Fatalf("the agent kept working with %d model calls past their deadline and its grace", stuckLimit)
			}
			if !h.agent.Stuck() {
				t.Error("the agent stopped but does not say it gave up its goroutines")
			}
			for n, work := range h.contexts {
				if work.Err() == nil {
					t.Errorf("the context of %s did not end when the agent gave up its lease", h.runs[n])
				}
			}
			given := h.renewal(t, "giving up the leases", func(request agentwire.RenewRequest) bool { return len(request.Given) != 0 })
			for _, run := range h.runs {
				if !slices.Contains(given.Given, agentwire.Lease{Run: run, LeaseToken: "lease-" + run}) || slices.ContainsFunc(given.Leases, func(lease agentwire.Lease) bool { return lease.Run == run }) {
					t.Errorf("the renewal after the grace renews %+v and gives up %+v; want %s given up", given.Leases, given.Given, run)
				}
			}
			if given.Health.StuckGoroutines != stuckLimit {
				t.Errorf("the renewal that gave up the leases counts %d stuck goroutines, want %d", given.Health.StuckGoroutines, stuckLimit)
			}
		})
	}
}

// TestAStuckModelCallGivesUpItsLeaseTwelveSecondsPastItsDeadline: section 5 of the design gives one
// step the model call's timeout and 10 s, and the grace is one second longer than an end call may
// take. A model call that has not returned 12 s past its deadline has given up its lease to the
// server and counts one stuck goroutine.
func TestAStuckModelCallGivesUpItsLeaseTwelveSecondsPastItsDeadline(t *testing.T) {
	t.Parallel()
	for _, kind := range callKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			h := holdCalls(t, kind, 1)
			h.renewal(t, "holding the run's lease", h.renews)
			h.clock.advance(kind.deadline + 12*time.Second)
			given := h.renewal(t, "giving up the lease 12 s past the model call's deadline", func(request agentwire.RenewRequest) bool {
				return len(request.Given) != 0
			})
			if lease := (agentwire.Lease{Run: h.runs[0], LeaseToken: "lease-" + h.runs[0]}); !slices.Contains(given.Given, lease) || given.Health.StuckGoroutines != 1 {
				t.Errorf("the renewal gives up %+v and counts %d stuck goroutines; want %+v given up and 1", given.Given, given.Health.StuckGoroutines, lease)
			}
		})
	}
}

// TestAModelCallThatReturnsInsideItsGraceKeepsItsLease: a model call that returns after its
// deadline, but before the grace after it ends, is a call that failed: its run keeps its lease,
// also once the grace has passed, and the agent counts no stuck goroutine.
func TestAModelCallThatReturnsInsideItsGraceKeepsItsLease(t *testing.T) {
	t.Parallel()
	for _, kind := range callKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			h := holdCalls(t, kind, 1)
			h.clock.advance(kind.deadline + stuckGrace - time.Second)
			h.answer()
			select {
			case <-h.written:
			case <-time.After(10 * time.Second):
				t.Fatal("the released model call did not return")
			}
			h.written <- nil
			h.clock.advance(time.Hour)
			h.freshRenewal(t, "holding the lease an hour after the call returned", func(request agentwire.RenewRequest) bool {
				return h.renews(request) && request.Health.StuckGoroutines == 0 && len(request.Given) == 0
			})
			if h.agent.Stuck() {
				t.Error("the agent gave up on a call that returned inside its grace")
			}
		})
	}
}

type pieceProser struct {
	first, more, second, release chan struct{}
}

func (p *pieceProser) Prose(_ context.Context, _ going.Bound, _, _ string, onText func(string) error) (going.Prosed, error) {
	_ = onText("The ferry ")
	close(p.first)
	<-p.more
	_ = onText("leaves at noon.")
	close(p.second)
	<-p.release
	return going.Prosed{Words: "The ferry leaves at noon."}, nil
}

// TestEachPieceOfAnAnswerGivesItsCallItsTimeAgain: an answer whose model goes on sending pieces
// keeps its lease past ProseTime and its grace counted from its first piece; once no piece came
// for ProseTime and the grace, the agent gives up its lease.
func TestEachPieceOfAnAnswerGivesItsCallItsTimeAgain(t *testing.T) {
	t.Parallel()
	clock := newClock()
	proser := &pieceProser{first: make(chan struct{}), more: make(chan struct{}), second: make(chan struct{}), release: make(chan struct{})}
	written := make(chan error, 1)
	defer func() {
		close(proser.release)
		<-written
	}()
	wire := levelWire(new(atomic.Int32), &agentwire.ProseBound{OutputTokens: 4000, Effort: "low"})
	renewals := make(chan agentwire.RenewRequest, 1024)
	wire.renew = func(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
		select {
		case renewals <- request:
		default:
		}
		return agentwire.RenewAnswer{}, clock.Sleep(ctx, 10*time.Millisecond)
	}
	agent := &Agent{Wire: wire, Proser: proser, Clock: clock}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	work, stop := context.WithCancelCause(ctx)
	agent.hold("run-pieces", "lease-pieces", stop)
	go func() {
		_, err := NewWork(agent, agentwire.ClaimedRun{ID: "run-pieces", LeaseToken: "lease-pieces"}).Question().Write(work, "Answer.", "when does the ferry leave", func(string) error { return nil })
		written <- err
	}()
	<-proser.first
	renewing := make(chan struct{})
	go func() {
		defer close(renewing)
		agent.renewals(ctx, func() {})
	}()
	defer func() { cancel(); <-renewing }()
	held := func(request agentwire.RenewRequest) bool {
		return slices.Contains(request.Leases, agentwire.Lease{Run: "run-pieces", LeaseToken: "lease-pieces"})
	}
	clock.advance(going.ProseTime)
	close(proser.more)
	<-proser.second
	clock.advance(going.ProseTime + stuckGrace - time.Second)
	freshRenewalOf(t, renewals, "inside the time the second piece gave", func(request agentwire.RenewRequest) bool {
		return held(request) && request.Health.StuckGoroutines == 0
	})
	clock.advance(2 * time.Second)
	renewalOf(t, renewals, "giving up the lease once no piece came for the time and the grace", func(request agentwire.RenewRequest) bool {
		return !held(request) && slices.Contains(request.Given, agentwire.Lease{Run: "run-pieces", LeaseToken: "lease-pieces"}) &&
			request.Health.StuckGoroutines == 1
	})
	if work.Err() == nil {
		t.Error("the run's context did not end when the agent gave up its lease")
	}
}
