package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const definedStore = `{"definitions":[{"words":"store","meaning":"The table where a held text waits until it posts.","links":[]}]}`

const heldTreeStoreQuiet = 500 * time.Millisecond

const heldTreeStorePool = 64

func requireShuttingDown(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "SHUTTING_DOWN" {
		t.Fatalf("%s answered %d %s, want 503 SHUTTING_DOWN before it commits anything", what, response.Code, response.Body.String())
	}
}

func lockedTable(t *testing.T, database *store.Store, table string) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), "lock table "+table+" in share mode"); err != nil {
		t.Fatalf("lock %s against writes: %v", table, err)
	}
	return holder
}

func releaseLock(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
}

func joinParkedOn(t *testing.T, served *server, still string) <-chan struct{} {
	t.Helper()
	return waitParkedIn(t, "shutdown's join", served.waitBackground, "api.(*server).waitBackground", still)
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
		rig := newRewriteRig(t, nil)
		askID := rig.ask(rewriteQuestion + " The store holds it.")
		rig.served.stopAdmission()
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice")
		requireShuttingDown(t, "a Define once admission stopped", response)
		if rows := countRows(t, rig.database, `select count(*) from definitions where ask_id = $1::uuid`, askID); rows != 0 {
			t.Fatalf("the refused Define committed %d definitions, want none", rows)
		}
		if calls := rig.defineCalls(); calls != 0 {
			t.Fatalf("the refused Define called the model %d times, want none", calls)
		}
	})
	t.Run("admission stopped between the reservation and the run's start", func(t *testing.T) {
		t.Parallel()
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		defer release()
		rig := newRewriteRigWith(t, nil, rewriteRigOptions{rules: []modeltest.Rule{{Contains: defineMarker, Reply: modeltest.Reply{Text: definedStore, Hold: held}}}})
		askID := rig.ask(rewriteQuestion + " The store holds it.")
		holder := lockedTable(t, rig.database, "definitions")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice")
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		rig.served.stopAdmission()
		releaseLock(t, holder)
		response := testwait.Receive(t, "the Define's answer once its commit went through", answered)
		if response.Code != http.StatusCreated {
			t.Fatalf("the Define reserved before the stop answered %d %s, want 201", response.Code, response.Body.String())
		}
		id := decodeBody[definitionRead](t, response).ID
		joined := joinParkedOn(t, rig.served, "the Define's run was still held in its model call")
		testwait.Until(t, "the Define's run to call the model", func() (int, bool) { calls := rig.defineCalls(); return calls, calls == 1 })
		release()
		testwait.Receive(t, "shutdown's join once the Define's run ended", joined)
		if finished := countRows(t, rig.database, `select count(*) from definitions where id = $1::uuid and finished_at is not null and failure is null`, id); finished != 1 {
			t.Fatalf("the Define's run left definition %s unfinished once the join returned, want it defined", id)
		}
	})
}

func TestAResumedDefineReservesItsRunBeforeItsClaim(t *testing.T) {
	t.Parallel()
	t.Run("admission stopped before the reservation", func(t *testing.T) {
		t.Parallel()
		rig := newRewriteRigWith(t, nil, rewriteRigOptions{clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
		id := rig.stoppedDefinition()
		rig.served.stopAdmission()
		if err := rig.served.resumeDefinition(t.Context(), id, "alice"); !errors.Is(err, errShuttingDown) {
			t.Fatalf("the claim once admission stopped answered %v, want an error that wraps %v", err, errShuttingDown)
		}
		if attempts := rig.definitionAttempts(id); attempts != 1 {
			t.Fatalf("the refused claim counted attempt %d, which no run takes; want the first attempt alone", attempts)
		}
	})
	t.Run("admission stopped between the reservation and the run's start", func(t *testing.T) {
		t.Parallel()
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		defer release()
		rig := newRewriteRigWith(t, nil, rewriteRigOptions{clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()), rules: []modeltest.Rule{
			{Contains: defineMarker, Once: true, Reply: modeltest.Reply{Text: definedStore}},
			{Contains: defineMarker, Reply: modeltest.Reply{Text: definedStore, Hold: held}},
		}})
		id := rig.stoppedDefinition()
		holder := rig.heldDefinition(id)
		claimed := make(chan error, 1)
		go func() { claimed <- rig.served.resumeDefinition(t.Context(), id, "alice") }()
		storetest.WaitForLockWaiters(t, holder, 1)
		rig.served.stopAdmission()
		releaseLock(t, holder)
		if err := testwait.Receive(t, "the claim once its definition's lock was released", claimed); err != nil {
			t.Fatalf("the claim reserved before the stop answered %v", err)
		}
		if attempts := rig.definitionAttempts(id); attempts != 2 {
			t.Fatalf("the claim counted attempt %d, want 2", attempts)
		}
		joined := joinParkedOn(t, rig.served, "the resumed Define's run was still held in its model call")
		testwait.Until(t, "the resumed Define's run to call the model", func() (int, bool) { calls := rig.defineCalls(); return calls, calls == 2 })
		release()
		testwait.Receive(t, "shutdown's join once the resumed Define's run ended", joined)
		if finished := countRows(t, rig.database, `select count(*) from definitions where id = $1::uuid and finished_at is not null and failure is null`, id); finished != 1 {
			t.Fatalf("the resumed run left definition %s unfinished once the join returned, want it defined", id)
		}
	})
}

func TestAnAskRewriteReservesItsRunBeforeItsFirstCommit(t *testing.T) {
	t.Parallel()
	t.Run("admission stopped before the reservation", func(t *testing.T) {
		t.Parallel()
		rig := newRewriteRig(t, nil)
		id := rig.ask(rewriteQuestion)
		rig.served.stopAdmission()
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+id+"/rewrites", nil, "alice")
		requireShuttingDown(t, "a Rewrite once admission stopped", response)
		if rows := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); rows != 0 {
			t.Fatalf("the refused Rewrite committed %d rewrite rows, want none", rows)
		}
		if calls := len(rig.rewriteRequests()); calls != 0 {
			t.Fatalf("the refused Rewrite called the model %d times, want none", calls)
		}
	})
	t.Run("admission stopped between the reservation and the run's start", func(t *testing.T) {
		t.Parallel()
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		defer release()
		rig := newRewriteRigWith(t, nil, rewriteRigOptions{rules: []modeltest.Rule{{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t), Hold: held}}}})
		id := rig.ask(rewriteQuestion)
		holder := lockedTable(t, rig.database, "ask_rewrites")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+id+"/rewrites", nil, "alice")
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		rig.served.stopAdmission()
		releaseLock(t, holder)
		if response := testwait.Receive(t, "the Rewrite's answer once its commit went through", answered); response.Code != http.StatusAccepted {
			t.Fatalf("the Rewrite reserved before the stop answered %d %s, want 202", response.Code, response.Body.String())
		}
		joined := joinParkedOn(t, rig.served, "the Rewrite's run was still held in its model call")
		testwait.Until(t, "the Rewrite's run to call the model", func() (int, bool) { calls := len(rig.rewriteRequests()); return calls, calls == 1 })
		release()
		testwait.Receive(t, "shutdown's join once the Rewrite's run ended", joined)
		if state := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1::uuid and state = $2`, id, model.RewriteRewritten); state != 1 {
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
	return dispatchRequest(t, handler, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "Who holds the store?"}, "alice")
}

func TestAGoingRequestReservesItsWorkerBeforeItRecordsItsRun(t *testing.T) {
	t.Parallel()
	t.Run("admission stopped before the reservation", func(t *testing.T) {
		t.Parallel()
		answerer := joinHeldAnswerer{entered: make(chan struct{}), release: make(chan struct{})}
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: answerer, clock: clocktest.Held()})
		served.stopAdmission()
		requireShuttingDown(t, "a going request once admission stopped", postGoingRequest(t, handler))
		if rows := countRows(t, database, `select count(*) from going_requests`); rows != 0 {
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
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: answerer, clock: clocktest.Held()})
		holder := lockedTable(t, database, "going_requests")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- postGoingRequest(t, handler) }()
		storetest.WaitForLockWaiters(t, holder, 1)
		served.stopAdmission()
		releaseLock(t, holder)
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
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		createInteractionIssue(t, handler, "HELD", "Heron nesting survey", "The herons nest by the reeds.")
		served.stopAdmission()
		requireShuttingDown(t, "a search once admission stopped", serveSearch(handler, searchAs("/api/v1/search?q=heron", "alice", "")))
		if rows := countRows(t, database, `select count(*) from search_records`); rows != 0 {
			t.Fatalf("the refused search stored %d records, want none", rows)
		}
	})
	t.Run("admission stopped between the reservation and the record's start", func(t *testing.T) {
		t.Parallel()
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		createInteractionIssue(t, handler, "HELD", "Heron nesting survey", "The herons nest by the reeds.")
		answer := newHeldWrite()
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			handler.ServeHTTP(answer, searchAs("/api/v1/search?q=heron", "alice", ""))
		}()
		testwait.Receive(t, "the search's answer to reach its writer, before its record starts", answer.writing)
		served.stopAdmission()
		close(answer.release)
		testwait.Receive(t, "the search's handler to return", answered)
		id := searchIDOf(t, "the search reserved before the stop", answer.ResponseRecorder)
		testwait.Returns(t, "shutdown's join", served.waitBackground)
		oneSearchRecord(t, database, "id = $1::uuid", id)
	})
}

const interruptTestPath = "/agents/" + interruptTestSession + "/interrupts"

func postInterrupt(t *testing.T, handler http.Handler, turnID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: turnID}, "alice")
}

type interruptSource struct {
	agentstream.Source
	answer func(send, reply context.Context, session, turn string) (agentstream.Frame, error)
}

func (s interruptSource) Interrupt(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
	return s.answer(send, reply, session, turn)
}

type stopWindowClock struct {
	*clocktest.Fake
	reached, release chan struct{}
	once             sync.Once
}

func (c *stopWindowClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	var caller [1]uintptr
	runtime.Callers(2, caller[:])
	if frame, _ := runtime.CallersFrames(caller[:]).Next(); strings.HasSuffix(frame.Function, ".(*server).waitForAgentStop") {
		c.once.Do(func() {
			close(c.reached)
			<-c.release
		})
	}
	return c.Fake.WithDeadline(ctx, at)
}

func joinParkedOnTheAgentInterrupts(t *testing.T, served *server, still string) <-chan struct{} {
	t.Helper()
	ids, joined := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(joined)
		ids <- goroutinetest.ID()
		served.waitBackground()
	}()
	id := testwait.Receive(t, "shutdown's join's goroutine to start", ids)
	awaitParked(t, "shutdown's join", id, "select", "duty.(*Work).WaitContext", func() string {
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
		stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: stream})
		served.stopAdmission()
		requireShuttingDown(t, "a stop request once admission stopped", postInterrupt(t, handler, "late"))
		if sent := stream.Interrupts(interruptTestSession); len(sent) != 0 {
			t.Fatalf("the refused stop request sent the stops %q to the session, want none", sent)
		}
	})
	t.Run("admission stopped between the reservation and the outcome log's start", func(t *testing.T) {
		t.Parallel()
		stream := agentstream.NewMemory()
		stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		entered, release := make(chan struct{}), make(chan struct{})
		source := interruptSource{Source: stream, answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
			close(entered)
			<-release
			return stream.Interrupt(send, reply, session, turn)
		}}
		logged, logger := serverLog()
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: source, logger: logger})
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- postInterrupt(t, handler, "held") }()
		testwait.Receive(t, "the stop to reach the session's transport", entered)
		served.stopAdmission()
		close(release)
		if response := testwait.Receive(t, "the stop request's answer", answered); response.Code != http.StatusOK {
			t.Fatalf("the stop request reserved before the stop of admission answered %d %s, want 200", response.Code, response.Body.String())
		}
		testwait.Returns(t, "shutdown's join", served.waitBackground)
		if line := logged.Lines(`msg="dispatch: agent stop"`); strings.Count(line, `msg="dispatch: agent stop"`) != 1 || !strings.Contains(line, "outcome=nothing_to_stop") {
			t.Fatalf("shutdown's join returned with the stop's outcome logged as %q, want its one line, which the stop reserved before the stop of admission:\n%s", line, logged.String())
		}
	})
	t.Run("admission stopped between its two reservations and its launches", func(t *testing.T) {
		t.Parallel()
		window := &stopWindowClock{Fake: clocktest.New(time.Now()), reached: make(chan struct{}), release: make(chan struct{})}
		defer window.Set(window.Now().Add(stopAnswerWait + lateStopAnswerWindow))
		stream := agentstream.NewMemory()
		stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		entered, held := make(chan struct{}), make(chan struct{})
		answer := sync.OnceFunc(func() { close(held) })
		defer answer()
		source := interruptSource{Source: stream, answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
			close(entered)
			<-held
			return stream.Interrupt(send, reply, session, turn)
		}}
		launch := sync.OnceFunc(func() { close(window.release) })
		defer launch()
		logged, logger := serverLog()
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: source, logger: logger, clock: window})
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- postInterrupt(t, handler, "held") }()
		testwait.Receive(t, "the stop to reach its first deadline after both its reservations", window.reached)
		if reserved := served.agentInterrupts.Running(); reserved != 1 {
			t.Fatalf("before the stop launches its workers the server counts %d agent interrupts, want the one place the stop reserved", reserved)
		}
		served.stopAdmission()
		launch()
		testwait.Receive(t, "the stop to reach the session's transport once admission stopped", entered)
		joined := joinParkedOnTheAgentInterrupts(t, served, "the stop's transport was still held")
		answer()
		response := testwait.Receive(t, "the stop request's answer", answered)
		if response.Code != http.StatusOK {
			t.Fatalf("the stop request whose workers launched once admission stopped answered %d %s, want 200 with the session's answer", response.Code, response.Body.String())
		}
		if got := decodeBody[agentInterruptResponse](t, response); got.Outcome != agentstream.NothingToStop {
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
		stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: stream})
		served.agentInterrupts.Stop()
		requireShuttingDown(t, "a stop request refused its agent interrupt's place", postInterrupt(t, handler, "refused"))
		if sent := stream.Interrupts(interruptTestSession); len(sent) != 0 {
			t.Fatalf("the stop request refused its agent interrupt's place sent the stops %q to the session, want none", sent)
		}
		if held := served.detached.Running(); held != 0 {
			t.Fatalf("the stop request refused its agent interrupt's place left %d places held on the server's detached work, want none: "+
				"the place its collector reserved first given back", held)
		}
	})
}

func TestARelatedRecordRetryTheStopRefusesStillLogsItsLoss(t *testing.T) {
	t.Parallel()
	const message = "dispatch: related-item check not recorded"
	logged, logger := serverLog()
	served := register(http.NewServeMux(), t.Context(), Deps{Logger: logger})
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	served.stopAdmission()
	wrote := false
	served.retryRecord(context.DeadlineExceeded, func(context.Context) error {
		wrote = true
		return nil
	}, message, "rows", 1)
	testwait.Returns(t, "the server's join", served.waitBackground)
	if wrote {
		t.Fatal("the stop of admission let the related record's retry run")
	}
	if line := logged.Lines(message); !strings.Contains(line, "level=WARN") || !strings.Contains(line, "rows=1") {
		t.Fatalf("the refused retry logged %q, want its WARN naming the record it lost:\n%s", line, logged.String())
	}
	if retrying := served.relatedRecordRetrying.Load(); retrying != 0 {
		t.Fatalf("the refused retry left %d retries counted, want none", retrying)
	}
}
