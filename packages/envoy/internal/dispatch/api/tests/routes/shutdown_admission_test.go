//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const definedStore = `{"definitions":[{"words":"store","meaning":"The table where a held text waits until it posts.","links":[]}]}`

func requireShuttingDown(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "SHUTTING_DOWN" {
		t.Fatalf("%s answered %d %s, want 503 SHUTTING_DOWN before it commits anything", what, response.Code, response.Body.String())
	}
}

func joinParkedOn(t *testing.T, served *api.ServerForTest, still string) <-chan struct{} {
	t.Helper()
	return apitest.WaitParkedIn(t, "shutdown's join", api.ServerWaitBackgroundFuncForTest(served), "api.(*server).waitBackground", still)
}

func TestShutdownsJoinWaitsForTheRelaysOwnGoroutines(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	_, leave, _ := testserver.SubscribeRelay(t, *api.ServerEventRelayForTest(served))
	api.ServerBackgroundForTest(served).Stop()
	testwait.Until(t, "the server to count its wait for the relay alone", func() (map[string]int, bool) {
		running := api.ServerBackgroundForTest(served).Running()
		return running, maps.Equal(running, map[string]int{"relay": 1})
	})
	joined := joinParkedOn(t, served, "the relay still ran for its subscriber")
	leave()
	testwait.Receive(t, "shutdown's join once the relay's last subscriber left", joined)
}

type heldWrite struct {
	*httptest.ResponseRecorder
	writing, release chan struct{}
	once             sync.Once
}

func newHeldWrite() *heldWrite {
	return &heldWrite{ResponseRecorder: httptest.NewRecorder(), writing: make(chan struct{}), release: make(chan struct{})}
}

func (w *heldWrite) Write(body []byte) (int, error) {
	w.once.Do(func() {
		close(w.writing)
		<-w.release
	})
	return w.ResponseRecorder.Write(body)
}

func TestADefineReservesItsRunBeforeItsFirstCommit(t *testing.T) {
	t.Parallel()
	t.Run("admission stopped before the reservation", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewRewriteRig(t, nil)
		askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
		api.ServerBackgroundForTest(rig.Served).Stop()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice")
		requireShuttingDown(t, "a Define once admission stopped", response)
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from definitions where ask_id = $1::uuid`, askID); rows != 0 {
			t.Fatalf("the refused Define committed %d definitions, want none", rows)
		}
		if calls := rig.DefineCalls(); calls != 0 {
			t.Fatalf("the refused Define called the model %d times, want none", calls)
		}
	})
	t.Run("admission stopped between the reservation and the run's start", func(t *testing.T) {
		t.Parallel()
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		defer release()
		rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Rules: []modeltest.Rule{{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: definedStore, Hold: held}}}})
		askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
		holder := apitest.LockedTable(t, rig.Database, "definitions")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice")
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		api.ServerBackgroundForTest(rig.Served).Stop()
		apitest.ReleaseLock(t, holder)
		response := testwait.Receive(t, "the Define's answer once its commit went through", answered)
		if response.Code != http.StatusCreated {
			t.Fatalf("the Define reserved before the stop answered %d %s, want 201", response.Code, response.Body.String())
		}
		id := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, response).ID
		joined := joinParkedOn(t, rig.Served, "the Define's run was still held in its model call")
		testwait.Until(t, "the Define's run to call the model", func() (int, bool) { calls := rig.DefineCalls(); return calls, calls == 1 })
		release()
		testwait.Receive(t, "shutdown's join once the Define's run ended", joined)
		if finished := apitest.CountRows(t, rig.Database, `select count(*) from definitions where id = $1::uuid and finished_at is not null and failure is null`, id); finished != 1 {
			t.Fatalf("the Define's run left definition %s unfinished once the join returned, want it defined", id)
		}
	})
}

func TestAResumedDefineReservesItsRunBeforeItsClaim(t *testing.T) {
	t.Parallel()
	t.Run("admission stopped before the reservation", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
		id := rig.StoppedDefinition()
		api.ServerBackgroundForTest(rig.Served).Stop()
		if err := api.ServerResumeDefinitionForTest(rig.Served, t.Context(), id, "alice"); !errors.Is(err, core.ErrShuttingDown) {
			t.Fatalf("the claim once admission stopped answered %v, want an error that wraps %v", err, core.ErrShuttingDown)
		}
		if attempts := rig.DefinitionAttempts(id); attempts != 1 {
			t.Fatalf("the refused claim counted attempt %d, which no run takes; want the first attempt alone", attempts)
		}
	})
	t.Run("admission stopped between the reservation and the run's start", func(t *testing.T) {
		t.Parallel()
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		defer release()
		rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()), Rules: []modeltest.Rule{
			{Contains: apitest.DefineMarker, Once: true, Reply: modeltest.Reply{Text: definedStore}},
			{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: definedStore, Hold: held}},
		}})
		id := rig.StoppedDefinition()
		holder := rig.HeldDefinition(id)
		claimed := make(chan error, 1)
		go func() { claimed <- api.ServerResumeDefinitionForTest(rig.Served, t.Context(), id, "alice") }()
		storetest.WaitForLockWaiters(t, holder, 1)
		api.ServerBackgroundForTest(rig.Served).Stop()
		apitest.ReleaseLock(t, holder)
		if err := testwait.Receive(t, "the claim once its definition's lock was released", claimed); err != nil {
			t.Fatalf("the claim reserved before the stop answered %v", err)
		}
		if attempts := rig.DefinitionAttempts(id); attempts != 2 {
			t.Fatalf("the claim counted attempt %d, want 2", attempts)
		}
		joined := joinParkedOn(t, rig.Served, "the resumed Define's run was still held in its model call")
		testwait.Until(t, "the resumed Define's run to call the model", func() (int, bool) { calls := rig.DefineCalls(); return calls, calls == 2 })
		release()
		testwait.Receive(t, "shutdown's join once the resumed Define's run ended", joined)
		if finished := apitest.CountRows(t, rig.Database, `select count(*) from definitions where id = $1::uuid and finished_at is not null and failure is null`, id); finished != 1 {
			t.Fatalf("the resumed run left definition %s unfinished once the join returned, want it defined", id)
		}
	})
}

func TestAnAskRewriteReservesItsRunBeforeItsFirstCommit(t *testing.T) {
	t.Parallel()
	t.Run("admission stopped before the reservation", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewRewriteRig(t, nil)
		id := rig.Ask(apitest.RewriteQuestion)
		api.ServerBackgroundForTest(rig.Served).Stop()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/asks/"+id+"/rewrites", nil, "alice")
		requireShuttingDown(t, "a Rewrite once admission stopped", response)
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); rows != 0 {
			t.Fatalf("the refused Rewrite committed %d rewrite rows, want none", rows)
		}
		if calls := len(rig.RewriteRequests()); calls != 0 {
			t.Fatalf("the refused Rewrite called the model %d times, want none", calls)
		}
	})
	t.Run("admission stopped between the reservation and the run's start", func(t *testing.T) {
		t.Parallel()
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		defer release()
		rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Rules: []modeltest.Rule{{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), Hold: held}}}})
		id := rig.Ask(apitest.RewriteQuestion)
		holder := apitest.LockedTable(t, rig.Database, "ask_rewrites")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/asks/"+id+"/rewrites", nil, "alice")
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		api.ServerBackgroundForTest(rig.Served).Stop()
		apitest.ReleaseLock(t, holder)
		if response := testwait.Receive(t, "the Rewrite's answer once its commit went through", answered); response.Code != http.StatusAccepted {
			t.Fatalf("the Rewrite reserved before the stop answered %d %s, want 202", response.Code, response.Body.String())
		}
		joined := joinParkedOn(t, rig.Served, "the Rewrite's run was still held in its model call")
		testwait.Until(t, "the Rewrite's run to call the model", func() (int, bool) { calls := len(rig.RewriteRequests()); return calls, calls == 1 })
		release()
		testwait.Receive(t, "shutdown's join once the Rewrite's run ended", joined)
		if state := apitest.CountRows(t, rig.Database, `select count(*) from ask_rewrites where ask_id = $1::uuid and state = $2`, id, model.RewriteRewritten); state != 1 {
			t.Fatalf("the Rewrite's run left ask %s's rewrite unfinished once the join returned, want it rewritten", id)
		}
	})
}

type joinHeldAnswerer struct {
	entered, release chan struct{}
}

func (a joinHeldAnswerer) Run(ctx context.Context, _ going.Request, _ func(going.Event) error) error {
	close(a.entered)
	select {
	case <-a.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func postGoingRequest(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "Who holds the store?"}, "alice")
}

func TestAGoingRequestReservesItsWorkerBeforeItRecordsItsRun(t *testing.T) {
	t.Parallel()
	t.Run("admission stopped before the reservation", func(t *testing.T) {
		t.Parallel()
		answerer := joinHeldAnswerer{entered: make(chan struct{}), release: make(chan struct{})}
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer, Clock: clocktest.Held()})
		api.ServerBackgroundForTest(served).Stop()
		requireShuttingDown(t, "a going request once admission stopped", postGoingRequest(t, handler))
		if rows := apitest.CountRows(t, database, `select count(*) from going_requests`); rows != 0 {
			t.Fatalf("the refused going request recorded %d runs, want none", rows)
		}
		select {
		case <-answerer.entered:
			t.Fatal("the refused going request started its answer")
		default:
		}
	})
	t.Run("admission stopped between the reservation and the worker's start", func(t *testing.T) {
		t.Parallel()
		answerer := joinHeldAnswerer{entered: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(answerer.release) })
		defer release()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer, Clock: clocktest.Held()})
		holder := apitest.LockedTable(t, database, "going_requests")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- postGoingRequest(t, handler) }()
		storetest.WaitForLockWaiters(t, holder, 1)
		api.ServerBackgroundForTest(served).Stop()
		apitest.ReleaseLock(t, holder)
		if response := testwait.Receive(t, "the going request's answer once its run was recorded", answered); response.Code != http.StatusCreated {
			t.Fatalf("the going request reserved before the stop answered %d %s, want 201", response.Code, response.Body.String())
		}
		joined := joinParkedOn(t, served, "the going run's worker was still held in its answer")
		testwait.Receive(t, "the going run's worker to start its answer", answerer.entered)
		release()
		testwait.Receive(t, "shutdown's join once the going run's worker ended", joined)
	})
}

func TestASearchRouteReservesItsRecordBeforeItAnswers(t *testing.T) {
	t.Parallel()
	t.Run("admission stopped before the reservation", func(t *testing.T) {
		t.Parallel()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		apitest.CreateInteractionIssue(t, handler, "HELD", "Heron nesting survey", "The herons nest by the reeds.")
		api.ServerBackgroundForTest(served).Stop()
		requireShuttingDown(t, "a search once admission stopped", apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=heron", "alice", "")))
		if rows := apitest.CountRows(t, database, `select count(*) from search_records`); rows != 0 {
			t.Fatalf("the refused search stored %d records, want none", rows)
		}
	})
	t.Run("admission stopped between the reservation and the record's start", func(t *testing.T) {
		t.Parallel()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		apitest.CreateInteractionIssue(t, handler, "HELD", "Heron nesting survey", "The herons nest by the reeds.")
		answer := newHeldWrite()
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			handler.ServeHTTP(answer, apitest.SearchAs("/api/v1/search?q=heron", "alice", ""))
		}()
		testwait.Receive(t, "the search's answer to reach its writer, before its record starts", answer.writing)
		api.ServerBackgroundForTest(served).Stop()
		close(answer.release)
		testwait.Receive(t, "the search's handler to return", answered)
		id := apitest.SearchIDOf(t, "the search reserved before the stop", answer.ResponseRecorder)
		testwait.Returns(t, "shutdown's join", api.ServerWaitBackgroundFuncForTest(served))
		if records := testserver.SearchRecordsWhere(t, database, "id = $1::uuid", id); len(records) != 1 {
			t.Fatalf("the join returned with %d records of the search reserved before the stop, want one: %+v", len(records), records)
		}
	})
}

type stopWindowClock struct {
	*clocktest.Fake
	reached, release chan struct{}
	once             sync.Once
}

func (c *stopWindowClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	var caller [1]uintptr
	runtime.Callers(2, caller[:])
	if frame, _ := runtime.CallersFrames(caller[:]).Next(); strings.HasSuffix(frame.Function, ".(*Server).WaitForAgentStop") {
		c.once.Do(func() {
			close(c.reached)
			<-c.release
		})
	}
	return c.Fake.WithDeadline(ctx, at)
}

func joinParkedOnTheAgentInterrupts(t *testing.T, served *api.ServerForTest, still string) <-chan struct{} {
	t.Helper()
	ids, joined := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(joined)
		ids <- goroutinetest.ID()
		api.ServerWaitBackgroundForTest(served)
	}()
	id := testwait.Receive(t, "shutdown's join's goroutine to start", ids)
	apitest.AwaitParked(t, "shutdown's join", id, "select", "duty.(*Work).WaitContext", func() string {
		select {
		case <-joined:
			return "shutdown's join returned while " + still
		default:
			return ""
		}
	})
	return joined
}

func TestAStopRequestReservesItsWorkBeforeTheStopIsSent(t *testing.T) {
	t.Parallel()
	t.Run("admission stopped before the reservation", func(t *testing.T) {
		t.Parallel()
		stream := agentstream.NewMemory()
		stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: stream})
		api.ServerBackgroundForTest(served).Stop()
		requireShuttingDown(t, "a stop request once admission stopped", testserver.PostInterrupt(t, handler, "late"))
		if sent := stream.Interrupts(apitest.InterruptTestSession); len(sent) != 0 {
			t.Fatalf("the refused stop request sent the stops %q to the session, want none", sent)
		}
	})
	t.Run("admission stopped between the reservation and the outcome log's start", func(t *testing.T) {
		t.Parallel()
		stream := agentstream.NewMemory()
		stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		entered, release := make(chan struct{}), make(chan struct{})
		source := apitest.InterruptSource{Source: stream, Answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
			close(entered)
			<-release
			return stream.Interrupt(send, reply, session, turn)
		}}
		logged, logger := apitest.ServerLog()
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Logger: logger})
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- testserver.PostInterrupt(t, handler, "held") }()
		testwait.Receive(t, "the stop to reach the session's transport", entered)
		api.ServerBackgroundForTest(served).Stop()
		close(release)
		if response := testwait.Receive(t, "the stop request's answer", answered); response.Code != http.StatusOK {
			t.Fatalf("the stop request reserved before the stop of admission answered %d %s, want 200", response.Code, response.Body.String())
		}
		testwait.Returns(t, "shutdown's join", api.ServerWaitBackgroundFuncForTest(served))
		if line := logged.Lines(`msg="dispatch: agent stop"`); strings.Count(line, `msg="dispatch: agent stop"`) != 1 || !strings.Contains(line, "outcome=nothing_to_stop") {
			t.Fatalf("shutdown's join returned with the stop's outcome logged as %q, want its one line, which the stop reserved before the stop of admission:\n%s", line, logged.String())
		}
	})
	t.Run("admission stopped between its two reservations and its launches", func(t *testing.T) {
		t.Parallel()
		window := &stopWindowClock{Fake: clocktest.New(time.Now()), reached: make(chan struct{}), release: make(chan struct{})}
		defer window.Set(window.Now().Add(conversations.StopAnswerWaitForTest + conversations.LateStopAnswerWindowForTest))
		stream := agentstream.NewMemory()
		stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		entered, held := make(chan struct{}), make(chan struct{})
		answer := sync.OnceFunc(func() { close(held) })
		defer answer()
		source := apitest.InterruptSource{Source: stream, Answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
			close(entered)
			<-held
			return stream.Interrupt(send, reply, session, turn)
		}}
		launch := sync.OnceFunc(func() { close(window.release) })
		defer launch()
		logged, logger := apitest.ServerLog()
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Logger: logger, Clock: window})
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- testserver.PostInterrupt(t, handler, "held") }()
		testwait.Receive(t, "the stop to reach its first deadline after both its reservations", window.reached)
		if reserved := served.AgentInterrupts.Running(); reserved != 1 {
			t.Fatalf("before the stop launches its workers the server counts %d agent interrupts, want the one place the stop reserved", reserved)
		}
		api.ServerBackgroundForTest(served).Stop()
		launch()
		testwait.Receive(t, "the stop to reach the session's transport once admission stopped", entered)
		joined := joinParkedOnTheAgentInterrupts(t, served, "the stop's transport was still held")
		answer()
		response := testwait.Receive(t, "the stop request's answer", answered)
		if response.Code != http.StatusOK {
			t.Fatalf("the stop request whose workers launched once admission stopped answered %d %s, want 200 with the session's answer", response.Code, response.Body.String())
		}
		if got := apitest.DecodeBody[conversations.AgentInterruptResponseForTest](t, response); got.Outcome != agentstream.NothingToStop {
			t.Fatalf("the stop request whose workers launched once admission stopped answered %+v, want the session's %s", got, agentstream.NothingToStop)
		}
		testwait.Receive(t, "shutdown's join once the stop's workers and its outcome log ended", joined)
		if line := logged.Lines(`msg="dispatch: agent stop"`); strings.Count(line, `msg="dispatch: agent stop"`) != 1 || !strings.Contains(line, "outcome=nothing_to_stop") {
			t.Fatalf("shutdown's join returned with the stop's outcome logged as %q, want its one line:\n%s", line, logged.String())
		}
	})
	t.Run("its second reservation refused", func(t *testing.T) {
		t.Parallel()
		stream := agentstream.NewMemory()
		stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: stream})
		served.AgentInterrupts.Stop()
		requireShuttingDown(t, "a stop request refused its agent interrupt's place", testserver.PostInterrupt(t, handler, "refused"))
		if sent := stream.Interrupts(apitest.InterruptTestSession); len(sent) != 0 {
			t.Fatalf("the stop request refused its agent interrupt's place sent the stops %q to the session, want none", sent)
		}
		if held := api.ServerDetachedForTest(served).Running(); held != 0 {
			t.Fatalf("the stop request refused its agent interrupt's place left %d places held on the server's detached work, want none: "+
				"the place its collector reserved first given back", held)
		}
	})
}

func TestARelatedRecordRetryTheStopRefusesStillLogsItsLoss(t *testing.T) {
	t.Parallel()
	const message = "dispatch: related-item check not recorded"
	logged, logger := apitest.ServerLog()
	served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{Logger: logger})
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	api.ServerBackgroundForTest(served).Stop()
	wrote := false
	searchkit.ServerRetryRecordForTest(served.Server, t.Context(), context.DeadlineExceeded, func(context.Context) error {
		wrote = true
		return nil
	}, message, "rows", 1)
	testwait.Returns(t, "the server's join", api.ServerWaitBackgroundFuncForTest(served))
	if wrote {
		t.Fatal("the stop of admission let the related record's retry run")
	}
	if line := logged.Lines(message); !strings.Contains(line, "level=WARN") || !strings.Contains(line, "rows=1") {
		t.Fatalf("the refused retry logged %q, want its WARN naming the record it lost:\n%s", line, logged.String())
	}
	if retrying := api.ServerRelatedRecordRetryingForTest(served).Load(); retrying != 0 {
		t.Fatalf("the refused retry left %d retries counted, want none", retrying)
	}
}

func TestAKeyedWriteOnceDetachedWorkClosedIsRefusedAsShuttingDownAndClaimsNoKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	api.ServerBackgroundForTest(rig.Server).Stop()
	response := rig.Send(t, "a", nil, "alice", "after-close")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "SHUTTING_DOWN" {
		t.Fatalf("a keyed write once detached work closed: status=%d code=%s, want 503 SHUTTING_DOWN", response.Code, code)
	}
	if runs := rig.Runs.Load(); runs != 0 {
		t.Fatalf("the refused keyed write ran its handler %d times, want none", runs)
	}
	if rows := rig.Rows(t); rows != 0 {
		t.Fatalf("the refused keyed write left %d key rows, want none", rows)
	}
}

func TestADeliverySweepOnceDetachedWorkClosedSendsNothingAndLeavesTheSideQuestionOwed(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
	testserver.CreateTestIssue(t, handler, "SHUT", "An owed side question")
	document := testserver.CreateProjectDocument(t, handler, "SHUT", "Glossary", "# Glossary\n\nA word.\n").ID
	id := testserver.SweepRig{T: t, Database: database}.StrandSideQuestions(document, 1, "30 seconds")[0]
	api.ServerBackgroundForTest(served).Stop()
	if err := api.ServerSettleOwedDeliveriesForTest(served, context.Background()); err != nil {
		t.Fatalf("the sweep pass once detached work closed returned %v, want nil", err)
	}
	if keys := apitest.KeysOf(sends); len(keys) != 0 {
		t.Fatalf("the sweep pass once detached work closed sent %v, want nothing", keys)
	}
	var owed bool
	if err := database.Pool.QueryRow(context.Background(), `select question_owed from definitions where id = $1::uuid`, id).Scan(&owed); err != nil {
		t.Fatalf("read the side question: %v", err)
	}
	if !owed {
		t.Fatal("the sweep pass once detached work closed settled the side question, want it left owed")
	}
}

func TestARewriteSideQuestionOnceDetachedWorkClosedAnswersNoSideAnswer(t *testing.T) {
	t.Parallel()
	served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	api.ServerBackgroundForTest(served).Stop()
	answers := api.ServerAskRewriteSideQuestionForTest(served, t.Context(), t.Context(), asks.AskRewriteRunForTest{}, reviewer.Subject{}, time.Time{})
	if side := testwait.Receive(t, "the refused side question's answer", answers); asks.SideAnswerAnswerForTest(&side).Text != "" || asks.SideAnswerMessageForTest(&side) != "" {
		t.Fatalf("the refused side question answered %+v, want no side answer", side)
	}
}
