//go:build testhooks

package going_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldCardModelCall struct {
	words string
	ctx   context.Context
	reply chan struct{}
}

type heldWindowAnswerer struct {
	entered chan heldCardModelCall
}

func (a heldWindowAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	call := heldCardModelCall{words: request.Words, ctx: ctx, reply: make(chan struct{})}
	a.entered <- call
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-call.reply:
		if err := emit(going.Text("The ferry left.")); err != nil {
			return err
		}
		return emit(going.End(3, 0))
	}
}

func startWindowCard(t *testing.T, h http.Handler, login, words string) apitest.AskedRun {
	t.Helper()
	asked := apitest.DispatchRequest(t, h, http.MethodPost, "/api/v2/going-requests", map[string]string{"words": words}, login)
	return apitest.DecodeBody[apitest.AskedRun](t, apitest.WantStatus(t, "start short card", asked, http.StatusCreated))
}

func requireWindowFrame(t *testing.T, rig testserver.GoingRoutesRig, id, expected string) {
	t.Helper()
	frames := strings.Join(rig.AwaitTerminal(t, id), "\n")
	if !strings.Contains(frames, expected) {
		t.Fatalf("card frames = %q, want %q", frames, expected)
	}
}

func TestShortCardAcceptsAnAnswerAfterThirtyOneSeconds(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, Clock: clock})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	run := startWindowCard(t, h, "alice", "When did the ferry leave?")
	call := testwait.Receive(t, "the card's model call", model.entered)
	defer close(call.reply)
	clock.Advance(run.CreatedAt.Add(31 * time.Second).Sub(clock.Now()))
	if err := call.ctx.Err(); err != nil {
		t.Fatalf("card stopped before the model answered at 31 seconds: %v", err)
	}
	if got := run.EndsAt.Sub(run.CreatedAt); got != 20*time.Minute {
		t.Errorf("recorded window = %v, want 20 minutes", got)
	}
	call.reply <- struct{}{}
	requireWindowFrame(t, rig, run.ID, "The ferry left.")
}

func TestShortCardStopsANonReplyingModelAtTwentyMinutes(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, Clock: clock})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	run := startWindowCard(t, h, "alice", "What is the unresponsive model doing?")
	call := testwait.Receive(t, "the held model call", model.entered)
	defer close(call.reply)
	if got := run.EndsAt.Sub(run.CreatedAt); got != 20*time.Minute {
		t.Fatalf("recorded window = %v, want 20 minutes", got)
	}
	clock.Advance(run.EndsAt.Add(-time.Millisecond).Sub(clock.Now()))
	if err := call.ctx.Err(); err != nil {
		t.Fatalf("model stopped before its window ended: %v", err)
	}
	clock.Advance(time.Millisecond)
	testwait.Receive(t, "the model window to close", call.ctx.Done())
	if !errors.Is(call.ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("model context ended with %v, want deadline", call.ctx.Err())
	}
	requireWindowFrame(t, rig, run.ID, "ANSWER_DID_NOT_ARRIVE")
}

func TestShortCardSupersedesTheSamePersonsEarlierQuestion(t *testing.T) {
	t.Parallel()
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 2)}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	first := startWindowCard(t, h, "alice", "When did the ferry leave?")
	old := testwait.Receive(t, "the first model call", model.entered)
	defer close(old.reply)
	second := startWindowCard(t, h, "alice", "When does the next ferry leave?")
	fresh := testwait.Receive(t, "the replacement model call", model.entered)
	defer close(fresh.reply)
	if err := context.Cause(old.ctx); err == nil || err.Error() != "ANSWER_SUPERSEDED" {
		t.Fatalf("replacement started while the first card was not superseded: %v", err)
	}
	if fresh.ctx.Err() != nil || first.ID == second.ID {
		t.Fatalf("the replacement did not have a live independent run: first=%s second=%s error=%v", first.ID, second.ID, fresh.ctx.Err())
	}
	requireWindowFrame(t, rig, first.ID, "ANSWER_SUPERSEDED")
}

func TestShortCardWaitsForAFreeModelSlot(t *testing.T) {
	t.Parallel()
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 33)}
	var logins []string
	for i := range 33 {
		logins = append(logins, fmt.Sprintf("window-%d@example.test", i))
	}
	queueing := &personSlotTries{person: logins[32]}
	h, db, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, Tracer: queueing})
	apitest.SeedPeople(t, db, logins...)
	var held []heldCardModelCall
	defer func() {
		for _, call := range held {
			close(call.reply)
		}
	}()
	for _, login := range logins[:32] {
		startWindowCard(t, h, login, "Can this card reach the model?")
		held = append(held, testwait.Receive(t, "a reserved model slot", model.entered))
	}
	startWindowCard(t, h, logins[32], "Does this card wait for a slot?")
	testwait.Eventually(t, "the 33rd card to take its person's slot, the step before the model's", func() bool { return queueing.sent.Load() > 0 })
	apitest.AwaitParked(t, "the 33rd card", queueing.card.Load(), "select", "going.takeShortCardSlot", func() string {
		select {
		case call := <-model.entered:
			held = append(held, call)
			return "33rd card reached the model while all 32 slots were held"
		default:
			return ""
		}
	})
	held[0].reply <- struct{}{}
	queued := testwait.Receive(t, "the queued card to take the freed slot", model.entered)
	held = append(held, queued)
	if queued.words != "Does this card wait for a slot?" {
		t.Fatalf("unexpected model request after releasing a slot: %q", queued.words)
	}
}

func TestShortCardStoresTheServerRestartEndingOnShutdown(t *testing.T) {
	t.Parallel()
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	model := heldWindowAnswerer{entered: make(chan heldCardModelCall, 1)}
	h, db, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: model, Lifetime: lifetime})
	rig := testserver.GoingRoutesRig{Handler: h, Database: db, Server: testserver.DirectServer(deps)}
	run := startWindowCard(t, h, "alice", "Will this answer survive a restart?")
	call := testwait.Receive(t, "a model request before shutdown", model.entered)
	defer close(call.reply)
	stop()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-call.ctx.Done():
	case <-timer.C:
		t.Fatal("server shutdown did not stop the card's model")
	}
	requireWindowFrame(t, rig, run.ID, "SERVER_RESTARTED")
}
