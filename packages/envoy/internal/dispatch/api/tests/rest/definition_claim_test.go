//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type claimCut struct {
	leave     context.CancelFunc
	committed func() bool

	mu         sync.Mutex
	claimEnded func() error
	left       bool
}

func (c *claimCut) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.claimEnded == nil && strings.Contains(data.SQL, "update definitions d set heartbeat_at = now()") {
		c.claimEnded = ctx.Err
	}
	return ctx
}

func (c *claimCut) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *claimCut) endsTheAnswer() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.claimEnded == nil || c.left || !c.committed() {
		return false
	}
	c.left = true
	c.leave()
	return c.claimEnded() != nil
}

type claimCutConn struct {
	net.Conn
	cut *claimCut
}

func (c *claimCutConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err == nil && c.cut.endsTheAnswer() {
		return 0, os.ErrDeadlineExceeded
	}
	return n, err
}

func TestADefinitionAttemptCountedAsItsCallerLeavesIsRun(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.StoppedDefinition()
	caller, leave := context.WithCancel(t.Context())
	defer leave()
	cut := &claimCut{leave: leave, committed: func() bool { return rig.DefinitionAttempts(id) == 2 }}
	deps := (*api.ServerDepsForTest(rig.Served))
	deps.Store = storetest.Reopened(t, rig.Database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = cut
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &claimCutConn{Conn: conn, cut: cut}, nil
		}
	})
	served := testserver.DirectServer(deps)
	testcleanup.Add(t, func() { testwait.Returns(t, "the recovered run to end", api.ServerDetachedForTest(served).Wait) })

	err := api.ServerResumeDefinitionForTest(served, caller, id, "alice")
	if caller.Err() == nil {
		t.Fatalf("the caller never left between the claim's commit and its answer, so the test forced nothing: %v", err)
	}
	if err != nil {
		t.Fatalf("attempt %d of 3 is counted and nothing runs it, because its caller left before the claim's answer: %v",
			rig.DefinitionAttempts(id), err)
	}
	read := rig.CompletedDefinition("alice", graphkit.DefinitionReadForTest{ID: id, State: graphkit.DefinitionDefiningForTest})
	if read.State != graphkit.DefinitionDefinedForTest || len(read.Definitions) != 1 {
		t.Fatalf("the definition after the recovered run = %+v, want its one meaning", read)
	}
	if attempts, calls := rig.DefinitionAttempts(id), rig.DefineCalls(); attempts != 2 || calls != 2 {
		t.Fatalf("%d attempts and %d model calls, want the first run's and the recovered run's", attempts, calls)
	}
}

func TestADefinitionAttemptIsNotCountedAfterItsCallerOrTheServerEnded(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.StoppedDefinition()
	live := t.Context()
	ended, end := context.WithCancel(live)
	end()
	for _, end := range []struct {
		what             string
		caller, lifetime context.Context
	}{
		{what: "the caller had left", caller: ended, lifetime: live},
		{what: "the server had stopped", caller: live, lifetime: ended},
	} {
		served := testserver.DirectServer((*api.ServerDepsForTest(rig.Served)))
		(*api.ServerLifetimeForTest(served)) = end.lifetime
		err := api.ServerResumeDefinitionForTest(served, end.caller, id, "alice")
		testwait.Returns(t, "a run that should not have started", api.ServerDetachedForTest(served).Wait)
		if attempts := rig.DefinitionAttempts(id); attempts != 1 {
			t.Fatalf("%s, and the claim counted attempt %d (%v), which no worker runs", end.what, attempts, err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s, and the claim answered %v, want an error that wraps context.Canceled", end.what, err)
		}
	}
}

func TestADefinitionIsNotClaimedAfterItsCallerEndedInTheWaitForAConnection(t *testing.T) {
	t.Parallel()
	for _, end := range []struct {
		name   string
		caller func(context.Context) (caller context.Context, end func())
		want   error
	}{
		{name: "the caller left", want: context.Canceled, caller: func(ctx context.Context) (context.Context, func()) {
			return context.WithCancel(ctx)
		}},
		{name: "the pass reached its cutoff and its timer has not fired", want: core.ErrSweepCutoff, caller: func(ctx context.Context) (context.Context, func()) {
			ticks := clocktest.New(time.Now())
			cutoff := core.SweepCutoff{Clock: ticks, At: ticks.Now().Add(usecases.MaintenanceSweepInterval)}
			return context.WithValue(ctx, core.SweepCutoffKey{}, cutoff), func() { ticks.Set(cutoff.At) }
		}},
	} {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
			id := rig.StoppedDefinition()
			fake := clocktest.New(time.Now())
			deps := (*api.ServerDepsForTest(rig.Served))
			deps.Clock, deps.Store = fake, storetest.SingleConnection(t, rig.Database)
			served := testserver.DirectServer(deps)
			held, err := deps.Store.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			release := sync.OnceFunc(held.Release)
			defer release()
			caller, leave := end.caller(t.Context())
			defer leave()
			claimed := make(chan error, 1)
			go func() { claimed <- api.ServerResumeDefinitionForTest(served, caller, id, "alice") }()
			fake.AwaitArmedAt(t, "the claim to begin", fake.Now().Add(graphkit.DefinitionClaimWaitForTest))
			leave()
			release()
			if err := testwait.Receive(t, "the claim whose caller ended", claimed); !errors.Is(err, end.want) {
				t.Errorf("the claim whose caller ended before it had a connection answered %v, want an error that wraps %v", err, end.want)
			}
			testwait.Returns(t, "a run that should not have started", api.ServerDetachedForTest(served).Wait)
			if attempts := rig.DefinitionAttempts(id); attempts != 1 {
				t.Errorf("the claim whose caller ended before it had a connection counted attempt %d", attempts)
			}
		})
	}
}

func TestAStoppedDefinitionIsClaimedByOneProcessAndNotAfterItsAnswer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.StoppedDefinition()
	other := testserver.DirectServer((*api.ServerDepsForTest(rig.Served)))
	testcleanup.Add(t, func() { testwait.Returns(t, "the other process's run to end", api.ServerDetachedForTest(other).Wait) })
	holder := rig.HeldDefinition(id)
	claims := make(chan error, 2)
	for _, process := range []*api.ServerForTest{rig.Served, other} {
		go func() { claims <- api.ServerResumeDefinitionForTest(process, t.Context(), id, "alice") }()
	}
	storetest.WaitForLockWaiters(t, holder, cap(claims))
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("let both claims go on: %v", err)
	}
	for range cap(claims) {
		if err := testwait.Receive(t, "both processes' claims", claims); err != nil {
			t.Fatalf("a claim beside another process's: %v", err)
		}
	}
	rig.CompletedDefinition("alice", graphkit.DefinitionReadForTest{ID: id, State: graphkit.DefinitionDefiningForTest})
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		update definitions set heartbeat_at = started_at where id = $1::uuid`, id); err != nil {
		t.Fatalf("lapse the answered definition's heartbeat: %v", err)
	}
	if err := api.ServerResumeDefinitionForTest(other, t.Context(), id, "alice"); err != nil {
		t.Fatalf("a claim of an answered definition: %v", err)
	}
	testwait.Returns(t, "the other process's runs to end", api.ServerDetachedForTest(other).Wait)
	testwait.Returns(t, "the first process's runs to end", api.ServerDetachedForTest(rig.Served).Wait)
	if attempts, calls := rig.DefinitionAttempts(id), rig.DefineCalls(); attempts != 2 || calls != 2 {
		t.Fatalf("%d attempts and %d model calls, want the first run's and one recovered run's", attempts, calls)
	}
}

func TestAClaimWithNoAnswerEndsAtItsLimitAndCountsNoAttempt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.StoppedDefinition()
	holder := rig.HeldDefinition(id)
	fake := clocktest.New(time.Now())
	deps := (*api.ServerDepsForTest(rig.Served))
	deps.Clock = fake
	served := testserver.DirectServer(deps)
	limit := fake.Now().Add(graphkit.DefinitionClaimWaitForTest)
	pass, stop := core.WithSweepCutoffForTest(t.Context(), fake, graphkit.DefinitionClaimWaitForTest/2)
	defer stop()
	claimed := make(chan error, 1)
	go func() { claimed <- api.ServerResumeDefinitionForTest(served, pass, id, "alice") }()
	storetest.WaitForLockWaiters(t, holder, 1)
	if armed := fake.Armed(); !slices.ContainsFunc(armed, limit.Equal) {
		t.Fatalf("a claim that waits for the database has the limits %v, want one at %v", armed, limit)
	}
	fake.Advance(graphkit.DefinitionClaimWaitForTest)
	err := testwait.Receive(t, "the claim to end at its limit", claimed)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the claim at its limit answered %v, want an error that wraps context.DeadlineExceeded", err)
	}
	if pass.Err() == nil || core.SweepPassErrorForTest(pass, err) == nil {
		t.Errorf("a pass that ended (%v) before the claim's limit takes %q for its own end, want it reported", pass.Err(), err)
	}
	testwait.Until(t, "the database to drop the ended claim (the waiting claims last read)", func() (int, bool) {
		waiting, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 0
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("free the definition: %v", err)
	}
	testwait.Returns(t, "a run that should not have started", api.ServerDetachedForTest(served).Wait)
	if attempts := rig.DefinitionAttempts(id); attempts != 1 {
		t.Fatalf("a claim that ended at its limit counted attempt %d", attempts)
	}
}

func TestAnOpenDefinitionStreamRecoversARunThatStopsLater(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	id := rig.StoppedDefinition()
	const draft = "The first run's draft."
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		update definitions set heartbeat_at = now() + interval '1 hour', draft = jsonb_build_object('definitions',
			jsonb_build_array(jsonb_build_object('words', 'store', 'meaning', $2::text))) where id = $1::uuid`,
		id, draft); err != nil {
		t.Fatalf("give the run a live heartbeat and a draft: %v", err)
	}
	stream := &apitest.DefinitionStreamRecorder{ResponseRecorder: httptest.NewRecorder(), OnFirstFrame: func() {
		if attempts := rig.DefinitionAttempts(id); attempts != 1 {
			t.Fatalf("the stream took attempt %d while the run was live", attempts)
		}
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			update definitions set heartbeat_at = started_at where id = $1::uuid`, id); err != nil {
			t.Fatalf("stop the run once the stream has sent its draft: %v", err)
		}
	}}
	request := httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, "/api/v2/definitions/"+id, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	apitest.Accepting(apitest.EventStream, request)
	rig.Handler.ServeHTTP(stream, request)

	if body := stream.Body.String(); !strings.Contains(body, draft) || !strings.Contains(body, "event: end") {
		t.Fatalf("the open stream sent %q, want the first run's draft and then its end", body)
	}
	if attempts, calls := rig.DefinitionAttempts(id), rig.DefineCalls(); attempts != 2 || calls != 2 {
		t.Fatalf("%d attempts and %d model calls after the open stream ended, want the first run's and the recovered run's", attempts, calls)
	}
	if read := rig.CompletedDefinition("alice", graphkit.DefinitionReadForTest{ID: id, State: graphkit.DefinitionDefiningForTest}); read.State != graphkit.DefinitionDefinedForTest {
		t.Fatalf("the definition after the open stream ended = %+v, want defined", read)
	}
}

// The claim's failure is held back until another process has the run live again, and the stream has
// read it so. A stream that takes its claim's result only at a read of a stopped run goes on then,
// and ends at that old failure once the run stops again, with no claim of the run it stopped at.
func TestADefinitionStreamEndsAtItsClaimsFailureWhileTheRunIsLiveAgain(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	failing := apitest.NewHeldStatement(t, "update definitions d set heartbeat_at = now()")
	rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()), Tracer: failing, Logger: logger})
	id := rig.StoppedDefinition()
	holder := rig.HeldDefinition(id)
	signIn := &endableSignIn{Identity: api.ServerDepsForTest(rig.Served).Identity, asking: func() {}}
	api.ServerDepsForTest(rig.Served).Identity = signIn
	reads := func(what string, want int64) {
		t.Helper()
		asked := signIn.asked.Load()
		apitest.WaitUntil(t, what, func() bool { return signIn.asked.Load() >= asked+want })
	}

	failing.Armed.Store(true)
	stream, ended := httptest.NewRecorder(), make(chan struct{})
	request := httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, "/api/v2/definitions/"+id, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	apitest.Accepting(apitest.EventStream, request)
	go func() {
		defer close(ended)
		rig.Handler.ServeHTTP(stream, request)
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	var cancelled int
	if err := holder.QueryRow(t.Context(), `
		select count(*) filter (where pg_cancel_backend(pid)) from (
			select distinct pid from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid))) claim`).
		Scan(&cancelled); err != nil || cancelled != 1 {
		t.Fatalf("cancel the stream's claim: %d cancelled, %v", cancelled, err)
	}
	testwait.Receive(t, "the stream's claim to fail", failing.Reached)
	if _, err := holder.Exec(t.Context(), `update definitions set heartbeat_at = now() + interval '1 hour' where id = $1::uuid`, id); err != nil {
		t.Fatalf("give the run a live heartbeat: %v", err)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("let the stream read the live run: %v", err)
	}
	reads("a read of the live run, between two questions", 2)
	failing.Let()
	testwait.Returns(t, "the claim to give its failure", api.ServerDetachedForTest(rig.Served).Wait)

	asked := signIn.asked.Load()
	apitest.WaitUntil(t, "the stream to end, or to read the live run three times more", func() bool {
		select {
		case <-ended:
			return true
		default:
			return signIn.asked.Load() >= asked+3
		}
	})
	select {
	case <-ended:
	default:
		t.Fatal("the stream goes on past its claim's failure while the run is live")
	}
	if sent := stream.Body.String(); sent != "" {
		t.Errorf("the stream sent %q, want nothing of a run that goes on elsewhere", sent)
	}
	if attempts := rig.DefinitionAttempts(id); attempts != 1 {
		t.Errorf("the failed claim counted attempt %d", attempts)
	}
	if lines := strings.Count(logged.String(), "resume a stopped Define"); lines != 1 {
		t.Errorf("the log has %d lines of the failed claim, want 1:\n%s", lines, logged.String())
	}
}

func TestARepeatedDefineIsAnsweredPendingByAStoppingServer(t *testing.T) {
	t.Parallel()
	hold, release := apitest.HeldReply(t)
	rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{
		Clock:   clocktest.TimeoutsAtGiveUp(t, clock.Real()),
		Timeout: testwait.UntilGiveUp(t),
		Rules: []modeltest.Rule{{Contains: apitest.DefineMarker, Once: true, Reply: modeltest.Reply{
			Text: `{"definitions":[{"words":"store","meaning":"The first run's answer.","links":[]}]}`,
			Hold: hold,
		}}},
	})
	body := map[string]any{"ask_id": rig.Ask("The store keeps the deploy record."), "words": []string{"store"}}
	const route, key = "/api/v2/definitions", "define-repeated-at-a-stop"
	created := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, route, body, "alice", key)
	if created.Code != http.StatusCreated {
		t.Fatalf("the first process answered %d %s, want 201", created.Code, created.Body)
	}
	id := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, created).ID
	testwait.Until(t, "the first process to call the held model (the calls last read)", func() (int, bool) {
		calls := rig.DefineCalls()
		return calls, calls == 1
	})
	testserver.StopDefinition(t, rig.Database, id)
	mux := http.NewServeMux()
	deps := (*api.ServerDepsForTest(rig.Served))
	deps.Notices = nil
	lifetime, stop := context.WithCancel(t.Context())
	stopping := api.RegisterForTest(mux, lifetime, deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, stopping) })
	stop()

	repeated := apitest.KeyedRequest(t, mux, http.MethodPost, route, body, "alice", key)
	if repeated.Code != http.StatusCreated || !apitest.Replayed(repeated) {
		t.Fatalf("the stopping server answered the repeat %d %s (replayed %v), want 201 replayed", repeated.Code, repeated.Body, apitest.Replayed(repeated))
	}
	if read := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, repeated); read.ID != id || read.State != graphkit.DefinitionDefiningForTest {
		t.Fatalf("the stopping server answered the repeat %+v, want definition %s still pending", read, id)
	}
	if attempts := rig.DefinitionAttempts(id); attempts != 1 {
		t.Fatalf("the stopping server counted attempt %d, which it cannot run", attempts)
	}
	release()
	if read := rig.CompletedDefinition("alice", graphkit.DefinitionReadForTest{ID: id, State: graphkit.DefinitionDefiningForTest}); read.State != graphkit.DefinitionDefinedForTest {
		t.Fatalf("the definition after its first run = %+v, want defined", read)
	}
}
