//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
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

func TestShortCardReplacementWaitsForOtherReplicaToReleaseThePerson(t *testing.T) {
	t.Parallel()
	old := heldReplicaCard{started: make(chan context.Context, 1), drain: make(chan struct{})}
	fresh := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	first, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: old})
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
	select {
	case early := <-fresh.entered:
		close(early.reply)
		t.Fatal("replacement entered the model while the old call was still draining")
	case <-time.After(200 * time.Millisecond):
	}
	close(old.drain)
	released = true
	next := testwait.Receive(t, "replacement after database slot release", fresh.entered)
	defer close(next.reply)
	requireWindowFrame(t, testserver.GoingRoutesRig{Handler: first, Database: db, Server: testserver.DirectServer(deps)}, original.ID, "ANSWER_SUPERSEDED")
}
