package api

import (
	"bufio"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/runlimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestWhoseClientStaysEndsAtTheRunLimit(t *testing.T) {
	t.Parallel()
	for _, held := range []struct {
		name, method, key string
		body              any
	}{
		{name: "a write without a key", method: http.MethodPatch, body: map[string]any{"status": "done"}},
		{name: "a write with a key", method: http.MethodPatch, key: "held", body: map[string]any{"status": "done"}},
		{name: "a read", method: http.MethodGet},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, handler, "TEST", "Held past the limit", "Context\n")
			runs := clocktest.New(fakeClockEpoch)
			served.deps.RunLimitClock = runs
			ctx := context.Background()
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if held.method == http.MethodGet {
				_, err = holder.Exec(ctx, `lock table issues in access exclusive mode`)
			} else {
				err = store.LockOwner(ctx, holder, store.IssueOwner(issue.Key))
			}
			if err != nil {
				t.Fatalf("hold what the request waits for: %v", err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- keyedRequest(t, handler, held.method, "/api/v1/issues/"+issue.Key, held.body, "alice", held.key)
			}()
			waitForDatabaseLocks(t, holder, 1)
			limit := fakeClockEpoch.Add(contracts.IdempotencyRunLimit)
			runs.AwaitArmedAt(t, "the request's run limit", limit)
			runs.Set(limit.Add(-time.Nanosecond))
			select {
			case early := <-answered:
				t.Fatalf("the request answered %d %s before its limit", early.Code, early.Body)
			default:
			}
			runs.Set(limit)
			if response := testwait.Receive(t, "the held request to end at its limit", answered); response.Code < http.StatusInternalServerError {
				t.Fatalf("the request held past its limit answered %d %s, want a 5xx", response.Code, response.Body)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if closed := countRows(t, database, `select count(*) from issues where closed_at is not null`); closed != 0 {
				t.Fatal("the write that ended at its limit closed the issue")
			}
			if held.key != "" {
				if claimed := countRows(t, database, `select count(*) from request_keys
					where idempotency_key = $1 and leased_at is not null`, held.key); claimed != 0 {
					t.Fatal("the write that ended at its limit still holds its request key")
				}
			}
		})
	}
}

func TestABodyThatStopsArrivingEndsItsWriteAtTheRunLimit(t *testing.T) {
	t.Parallel()
	start := time.Now()
	limit := start.Add(contracts.IdempotencyRunLimit)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "A body that stops", "Context\n")
	served.deps.RunLimitClock = clocktest.New(start)
	server := httptest.NewUnstartedServer(handler)
	listener := &deadlineListener{Listener: server.Listener}
	server.Listener = listener
	server.Start()
	testcleanup.Add(t, server.Close)
	for name, key := range map[string]string{"without a key": "", "with a key": "stopped"} {
		t.Run(name, func(t *testing.T) {
			header := http.Header{}
			header.Set("Content-Type", "application/json")
			header.Set("X-Dispatch-User", "alice")
			if key != "" {
				header.Set(contracts.IdempotencyKeyHeader, key)
			}
			body := sendPartOfBody(t, server.Listener.Addr().String(), http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
				header, 4096, []byte(`{"body":"`))
			conn := listener.of(t, body.connection.LocalAddr())
			conn.awaitWaitingAt(t, limit, body.sent)
			conn.reach()
			if response, answer := body.answer(); response.StatusCode < http.StatusBadRequest {
				t.Fatalf("the write whose body stopped answered %d %s, want a refusal", response.StatusCode, answer)
			}
			if !body.closedByServer() {
				t.Fatal("the connection of a body that stopped stayed open after the limit")
			}
			if wrong := conn.judge(limit); wrong != "" {
				t.Fatal(wrong)
			}
			if stored := countRows(t, database, `select (select count(*) from messages) + (select count(*) from request_keys)`); stored != 0 {
				t.Fatalf("the write whose body stopped left %d rows, want none", stored)
			}
		})
	}
}

type unreadListener struct {
	net.Listener
	sending chan time.Time
	ended   chan struct{}
}

func (l unreadListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &unreadConn{Conn: conn, listener: l}, nil
}

type unreadConn struct {
	net.Conn
	listener unreadListener
	mu       sync.Mutex
	deadline time.Time
}

func (c *unreadConn) SetDeadline(at time.Time) error {
	if err := c.SetWriteDeadline(at); err != nil {
		return err
	}
	return c.Conn.SetReadDeadline(at)
}

func (c *unreadConn) SetWriteDeadline(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = at
	return nil
}

func (c *unreadConn) Write([]byte) (int, error) {
	c.mu.Lock()
	deadline := c.deadline
	c.mu.Unlock()
	select {
	case c.listener.sending <- deadline:
	default:
	}
	<-c.listener.ended
	return 0, os.ErrDeadlineExceeded
}

func TestAnAnswerItsClientDoesNotTakeEndsAtTheRunLimit(t *testing.T) {
	t.Parallel()
	start := time.Now()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "An answer nobody takes", "Context\n")
	served.deps.RunLimitClock = clocktest.New(start)
	server := httptest.NewUnstartedServer(handler)
	listener := unreadListener{Listener: server.Listener, sending: make(chan time.Time, 1), ended: make(chan struct{})}
	server.Listener = listener
	server.Start()
	testcleanup.Add(t, server.Close)
	end := sync.OnceFunc(func() { close(listener.ended) })
	testcleanup.Add(t, end)
	header := http.Header{}
	header.Set("X-Dispatch-User", "alice")
	request := sendPartOfBody(t, server.Listener.Addr().String(), http.MethodGet, "/api/v1/issues/"+issue.Key, header, 0, nil)
	deadline := testwait.Receive(t, "the server to send the answer", listener.sending)
	if want := start.Add(contracts.IdempotencyRunLimit); !deadline.Equal(want) {
		t.Fatalf("the answer is sent under the write deadline %s, want the run limit %s", deadlineStamp(deadline), deadlineStamp(want))
	}
	end()
	if !request.closedByServer() {
		t.Fatal("the connection of an answer nobody took stayed open after the limit")
	}
}

func TestEveryRouteButTheEventStreamsRunsUnderTheLimit(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{RunLimitClock: clocktest.New(fakeClockEpoch)}}
	var unlimited []string
	for _, route := range served.routes() {
		served.limitRun(route, func(_ http.ResponseWriter, r *http.Request) {
			if limit, limited := runlimit.Of(r.Context()); !limited {
				unlimited = append(unlimited, route.Pattern)
			} else if want := fakeClockEpoch.Add(contracts.IdempotencyRunLimit); !limit.Until.Equal(want) {
				t.Errorf("%s %s ends at %s, want %s", route.Method, route.Pattern, limit.Until, want)
			}
		})(httptest.NewRecorder(), httptest.NewRequest(route.Method, "/", nil))
	}
	slices.Sort(unlimited)
	want := []string{
		"/api/v1/asks/{id}/rewrites/stream", "/api/v1/definitions/{id}/stream",
		"/api/v2/asks/{id}/rewrites/stream", "/api/v2/definitions/{id}/stream",
		"/api/v2/going-requests/{id}/stream", "/api/v2/going-runs/{id}/events",
	}
	if !slices.Equal(unlimited, want) {
		t.Fatalf("the routes without a run limit are %v, want %v", unlimited, want)
	}
}

func TestWorkThatOutlivesItsClientEndsAtItsRequestsLimit(t *testing.T) {
	t.Parallel()
	runs := clocktest.New(fakeClockEpoch)
	served := &server{deps: Deps{RunLimitClock: runs}}
	client, leave := context.WithCancel(t.Context())
	works := map[string]context.Context{}
	var commandRun context.Context
	served.limitRun(apiRoute{routeRow: routeRow{Method: http.MethodPost}}, func(_ http.ResponseWriter, r *http.Request) {
		runs.Advance(time.Minute)
		var end context.CancelFunc
		works["detached"], end = detachedFrom(r.Context())
		testcleanup.Add(t, end)
		works["outliving"], end = outlivingTheClient(r)
		testcleanup.Add(t, end)
		works["background"], end = runlimit.Within(r.Context(), context.Background())
		testcleanup.Add(t, end)
		works["work of a detached run"], end = runlimit.Within(works["background"], context.Background())
		testcleanup.Add(t, end)
		commandRun, _ = detachedFrom(runlimit.Without(r.Context()))
	})(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil).WithContext(client))
	leave()
	limit := fakeClockEpoch.Add(contracts.IdempotencyRunLimit)
	runs.Set(limit.Add(-time.Nanosecond))
	for name, work := range works {
		if err := work.Err(); err != nil {
			t.Errorf("%s work ended before the limit: %v", name, err)
		}
	}
	runs.Set(limit)
	for name, work := range works {
		if err := work.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s work at the limit: %v, want its deadline passed", name, err)
		}
	}
	if err := commandRun.Err(); err != nil {
		t.Errorf("a command-bar run ended with the limit of the request that began it: %v", err)
	}
}

func TestTheRunLimitLeavesACallItsOwnDefaultWait(t *testing.T) {
	t.Parallel()
	limited, end := (runlimit.Limit{Clock: clock.Real(), Until: time.Now().Add(contracts.IdempotencyRunLimit)}).End(t.Context())
	defer end()
	outer, outerShown := t.Context().Deadline()
	if at, shown := limited.Deadline(); shown != outerShown || !at.Equal(outer) {
		t.Fatalf("the run limit shows the deadline %s (%t), want the caller's %s (%t)", at, shown, outer, outerShown)
	}
}

func TestADrainAndAStreamedListingEndNoLaterThanTheRunLimit(t *testing.T) {
	t.Parallel()
	limited, end := (runlimit.Limit{Clock: clocktest.New(fakeClockEpoch), Until: fakeClockEpoch.Add(time.Minute)}).End(t.Context())
	defer end()
	for asked, want := range map[time.Duration]time.Duration{30 * time.Second: 30 * time.Second, 2 * time.Minute: time.Minute} {
		if got := runlimit.Before(limited, fakeClockEpoch.Add(asked)); !got.Equal(fakeClockEpoch.Add(want)) {
			t.Errorf("a deadline %s away becomes %s, want %s away", asked, got, want)
		}
	}
	if got := runlimit.Before(t.Context(), fakeClockEpoch); !got.Equal(fakeClockEpoch) {
		t.Errorf("a deadline outside a run limit becomes %s, want it unchanged", got)
	}
}

func TestARewriteStillWithTheModelFailsAtItsRequestsLimit(t *testing.T) {
	t.Parallel()
	hold, _ := heldReply(t)
	rig := newRewriteRig(t, nil, modeltest.Rule{Contains: rewriteMarker, Once: true, Reply: modeltest.Reply{Text: keptRewrite(t), Hold: hold}})
	runs := clocktest.New(fakeClockEpoch)
	id := rig.ask(rewriteQuestion)
	rig.served.deps.RunLimitClock = runs
	if started := rig.rewrite(id); !started.Started {
		t.Fatalf("the press answered %+v, want a rewrite started", started)
	}
	testwait.Until(t, "the rewrite to call the model", func() (int, bool) {
		calls := len(rig.rewriteRequests())
		return calls, calls == 1
	})
	runs.Set(fakeClockEpoch.Add(contracts.IdempotencyRunLimit))
	if reason := rig.waitRewrite(id, model.RewriteFailed); reason != askRewriteStopped {
		t.Errorf("the rewrite failed for %q, want %q", reason, askRewriteStopped)
	}
	if failed := countRows(t, rig.database, `select count(*) from events where type = 'ask.rewrite_failed' and payload->>'id' = $1`, id); failed != 0 {
		t.Errorf("the rewrite appended %d ask.rewrite_failed events after its request's limit, want none", failed)
	}
	if got := rig.question(id); got != rewriteQuestion {
		t.Fatalf("the ask whose rewrite ended at the limit asks %q, want its own words", got)
	}
}

func TestADefinitionIsStoredOnlyWithinItsLimits(t *testing.T) {
	t.Parallel()
	const served = "reviewer-2026-11"
	for _, row := range []struct {
		name                 string
		runPasses, ownPasses time.Duration
		state, failure       string
		model                string
	}{
		{name: "in time", state: definitionDefined, model: served},
		{name: "its request's limit passes", runPasses: contracts.IdempotencyRunLimit, state: definitionFailed, failure: definitionStopped, model: "reviewer"},
		{name: "its own bound passes", ownPasses: DefineBound, state: definitionFailed, failure: definitionStopped, model: "reviewer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			serverClock, runs := clocktest.New(time.Now()), clocktest.New(fakeClockEpoch)
			rig := newRewriteRigWith(t, nil, rewriteRigOptions{clock: serverClock, served: served})
			askID := rig.ask(rewriteQuestion + " The store holds it.")
			rig.served.deps.RunLimitClock = runs
			ctx := context.Background()
			if _, err := rig.database.Pool.Exec(ctx, `
				create function hold_finish() returns trigger language plpgsql as $$
				begin perform pg_advisory_xact_lock_shared(hashtext('a finished definition')); return new; end $$;
				create trigger hold_finish before update on definitions for each row
					when (old.finished_at is null and new.finished_at is not null) execute function hold_finish()`); err != nil {
				t.Fatalf("hold each definition's finish: %v", err)
			}
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext('a finished definition'))`); err != nil {
				t.Fatalf("take the lock each definition's finish waits for: %v", err)
			}
			response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("the Define: %d %s", response.Code, response.Body)
			}
			waitForDatabaseLocks(t, holder, 1)
			runs.Advance(row.runPasses)
			serverClock.Advance(row.ownPasses)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let the finish go: %v", err)
			}
			got := rig.completedDefinition("alice", decodeBody[definitionRead](t, response))
			if got.State != row.state || got.Failure != row.failure || (len(got.Definitions) != 0) != (row.state == definitionDefined) {
				t.Errorf("the definition ended %s (%q) with the definitions %+v, want %s (%q) and definitions only once defined",
					got.State, got.Failure, got.Definitions, row.state, row.failure)
			}
			if len(got.Calls) != 1 {
				t.Errorf("the definition records %d model calls, want its one", len(got.Calls))
			}
			if used := storedText(t, rig.database, "the Define use's model", `
				select coalesce(model, '') from word_questions where source = 'define' and text_key = 'define:' || $1`, got.ID); used != row.model {
				t.Errorf("the Define use names the model %q, want %q", used, row.model)
			}
		})
	}
}

func TestAnEventStreamStaysOpenPastTheRunLimit(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.ask(rewriteQuestion)
	rig.pressStopped(id)
	draft := func(body string) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(context.Background(), `update ask_rewrites set draft = $2 where ask_id = $1::uuid`, id, body); err != nil {
			t.Fatalf("write the run's draft: %v", err)
		}
	}
	draft("Ship the rev")
	runs := clocktest.New(fakeClockEpoch)
	rig.served.deps.RunLimitClock = runs
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/api/v2/asks/"+id+"/rewrites/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewReader(response.Body)
	next := func() string {
		t.Helper()
		var frame strings.Builder
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				t.Fatalf("the stream ended after %q: %v", frame.String(), err)
			}
			if line == "\n" {
				return streamFrames(frame.String())[0]
			}
			frame.WriteString(line)
		}
	}
	if first := next(); first != `draft {"body":"Ship the rev"}` {
		t.Fatalf("the stream's first frame = %q, want the run's draft", first)
	}
	runs.Advance(contracts.IdempotencyRunLimit + time.Minute)
	draft("Ship the revised")
	if later := next(); later != `draft {"body":"Ship the revised"}` {
		t.Fatalf("the stream's frame after the run limit = %q, want the run's newer draft", later)
	}
}
