//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestShortCardCancellationStopsModelOnAnotherReplica(t *testing.T) {
	t.Parallel()
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	first, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model})
	second := http.NewServeMux()
	t.Cleanup(api.Register(second, t.Context(), deps).Wait)
	run := startWindowCard(t, first, "alice", "When did the ferry leave?")
	call := testwait.Receive(t, "the originating replica's silent model", model.entered)
	defer close(call.reply)
	apitest.WantStatus(t, "cancel on the second replica", apitest.DispatchRequest(t, second, http.MethodPut,
		"/api/v2/going-requests/"+run.ID+"/cancellation", map[string]string{"reason": "stopped"}, "alice"), http.StatusOK)
	select {
	case <-call.ctx.Done():
		if cause := context.Cause(call.ctx); cause == nil || cause.Error() != "ANSWER_STOPPED" {
			t.Fatalf("originating model stopped with %v, want ANSWER_STOPPED", cause)
		}
	case <-time.After(time.Second):
		t.Fatal("committed cancellation on the other replica did not stop the originating model")
	}
}

type heldReplicaCard struct {
	started chan context.Context
	drain   chan struct{}
}

func (h heldReplicaCard) Run(ctx context.Context, _ going.Request, _ func(going.Event) error) error {
	h.started <- ctx
	<-h.drain
	return ctx.Err()
}

type personSlotTries struct {
	person string
	sent   atomic.Int64
	card   atomic.Uint64
}

func (p *personSlotTries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "insert into duty_holds ") && slices.Contains(data.Args, any("short-card:"+p.person)) {
		p.card.Store(goroutinetest.ID())
		p.sent.Add(1)
	}
	return ctx
}

func (*personSlotTries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestShortCardReplacementWaitsForOtherReplicaToReleaseThePerson(t *testing.T) {
	t.Parallel()
	tries := &personSlotTries{person: "alice"}
	old := heldReplicaCard{started: make(chan context.Context, 1), drain: make(chan struct{})}
	fresh := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	first, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: old, Tracer: tries})
	second := http.NewServeMux()
	deps.Answerer = fresh
	t.Cleanup(api.Register(second, t.Context(), deps).Wait)
	released := false
	defer func() {
		if !released {
			close(old.drain)
		}
	}()
	original := startWindowCard(t, first, "alice", "When did the ferry leave?")
	prior := testwait.Receive(t, "old model call", old.started)
	startWindowCard(t, second, "alice", "When does the next ferry leave?")
	select {
	case early := <-fresh.entered:
		close(early.reply)
		t.Fatal("replacement entered the model before the other replica released the person's slot")
	case <-prior.Done():
		if cause := context.Cause(prior); cause == nil || cause.Error() != "ANSWER_SUPERSEDED" {
			t.Fatalf("the old model stopped with %v, want ANSWER_SUPERSEDED", cause)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("replacement on another replica did not supersede the old model")
	}
	stopped := tries.sent.Load()
	testwait.Until(t, "the replacement's third try for the person's slot since the old call stopped, which shows that two tries took no slot while it drains (its tries since)", func() (int64, bool) {
		select {
		case early := <-fresh.entered:
			close(early.reply)
			t.Fatal("replacement entered the model while the old call was still draining")
		default:
		}
		sent := tries.sent.Load() - stopped
		return sent, sent >= 3
	})
	close(old.drain)
	released = true
	next := testwait.Receive(t, "replacement after database slot release", fresh.entered)
	defer close(next.reply)
	requireWindowFrame(t, testserver.GoingRoutesRig{Handler: first, Database: db, Server: testserver.DirectServer(deps)}, original.ID, "ANSWER_SUPERSEDED")
}
