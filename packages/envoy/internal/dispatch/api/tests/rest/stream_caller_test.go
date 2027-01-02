//go:build testhooks

package rest_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"

	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type endableSignIn struct {
	identity.Identity
	asked  atomic.Int64
	ended  atomic.Bool
	asking func()
}

func (e *endableSignIn) Login(r *http.Request) (string, error) {
	e.asked.Add(1)
	e.asking()
	if e.ended.Load() {
		return "", identity.ErrNoIdentity
	}
	return e.Identity.Login(r)
}

// An event stream asks for its caller's sign-in again and again, also while its run says nothing,
// and ends once the sign-in has: the run goes on, and the stream says nothing more. A frame whose
// read outlasted the sign-in is not sent, nor is one that follows, in the same read, the frame
// during whose write the sign-in ended: a client holds that write for as long as it reads nothing.
// Neither is an answer's withdrawal, where the sign-in ended during the write of the run's ending,
// nor a quiet command run's keepalive. Each frame leaves the server right after its question, so no
// question comes while one is written and not flushed: it would wait for the answer, and go out
// after the sign-in ended, once the stream returned. Nor does one come while the header is: it would
// go out with the frame that follows the question, and a client can hold it back by its body's end.
// A frame that the stream leaves unflushed as it returns counts as sent: the server sends it then.
// A definition's stream asks before it claims a run that stopped, so it starts none again for a caller
// whose sign-in has ended, and goes on asking while that claim waits for the run's row. Until the claim
// counts a new attempt, the draft it sent stands: a null tells the page that one started.
// The next question comes soon enough to end a going stream within revokedWithin of a revoke, although
// the process may keep a broker's answer for brokerAnswerHolds of it, longer than it keeps a sign-in.
//
// Controls: a stream that asks nothing is open until its run ends; the command run's stream that
// asks before its frames alone never asks while its run says nothing, and one that asks at each
// read of its run besides asks every 15 seconds, later than a sign-in may last; a command run's or a
// draft's that asks before its read alone sends the frame; one that asks once for all the frames of
// a read sends them all; one that asks no more once it holds a withdrawal, or before a keepalive,
// sends that; a command run's that flushes once for all the frames of a read holds the first while it
// asks for the second; one that flushes its header with its first frame holds the header at its
// first question; an answer's or a command run's that asks every three seconds outlives a broker
// token's revoke by more than revokedWithin; and a definition's that waits for its claim asks nothing
// until the claim ends, one that starts a claim at each read has several waiting, one that reads no
// draft while its claim waits sends a null, and one that asks after its claim alone counts another
// attempt of the run.
func TestAnEventStreamEndsOnceItsCallersSignInDoes(t *testing.T) {
	t.Parallel()
	type stream struct {
		served  *api.ServerForTest
		handler http.Handler
		path    string
		running func(t *testing.T) bool
	}
	running := func(served *api.ServerForTest, query string, args ...any) func(*testing.T) bool {
		return func(t *testing.T) bool {
			t.Helper()
			var goesOn bool
			if err := api.ServerDepsForTest(served).Store.Pool.QueryRow(t.Context(), query, args...).Scan(&goesOn); err != nil {
				t.Fatalf("read whether the run goes on: %v", err)
			}
			return goesOn
		}
	}
	answer := func(t *testing.T, options testserver.TestServerOptions) (stream, string) {
		t.Helper()
		handler, _, deps, served := testserver.NewRegisteredTestServer(t, options)
		run, err := api.ServerRecordGoingRequestForTest(testserver.DirectServer(deps), t.Context(), apitest.GoingAsker, "", "what drifted?")
		if err != nil {
			t.Fatalf("record the run: %v", err)
		}
		return stream{served, handler, "/api/v2/going-requests/" + run.ID + "/stream", running(served, `select ends_at > now() from going_requests where id = $1`, run.ID)}, run.ID
	}
	commandRun := func(t *testing.T, options testserver.TestServerOptions) (stream, string) {
		t.Helper()
		handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
		run := apitest.StartCommandBarRun(t, handler, "alice")
		return stream{served, handler, apitest.CommandBarRuns + "/" + run + "/events", running(served, `select state = 'queued' from going_runs where id = $1::uuid`, run)}, run
	}
	say := func(t *testing.T, s stream, id string, texts ...string) {
		t.Helper()
		pool := api.ServerDepsForTest(s.served).Store.Pool
		lease, err := goingrun.Claim(t.Context(), pool, "worker", 1)
		if err != nil || lease == nil || lease.ID != id {
			t.Fatalf("claim the run: %+v, %v", lease, err)
		}
		var frames []goingrun.Frame
		for _, text := range texts {
			frames = append(frames, goingrun.Frame{Name: "text", Data: []byte(`{"text":"` + text + `"}`)})
		}
		if _, err := goingrun.Append(t.Context(), pool, id, lease.LeaseToken, frames); err != nil {
			t.Fatalf("store the frames: %v", err)
		}
	}
	endable := func(s stream) *endableSignIn {
		signIn := &endableSignIn{Identity: api.ServerDepsForTest(s.served).Identity}
		api.ServerDepsForTest(s.served).Identity = signIn
		return signIn
	}
	open := func(t *testing.T, s stream, signIn *endableSignIn, wrote func(), headers ...http.Header) (*apitest.StartedSink, <-chan struct{}) {
		t.Helper()
		sink := &apitest.StartedSink{GoingStreamSink: &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 1)}, Started: make(chan struct{}), Wrote: wrote}
		signIn.asking = func() {
			if held := sink.Unflushed.String(); held != "" || sink.HeaderHeld {
				t.Errorf("the stream asks for its caller while it holds %q (its header too: %t), written and not flushed", held, sink.HeaderHeld)
			}
		}
		request := apitest.Accepting(apitest.EventStream, httptest.NewRequest(http.MethodGet, s.path, nil))
		request.Header.Set(identity.UserHeader, "alice")
		for _, header := range headers {
			for name, values := range header {
				request.Header[name] = values
			}
		}
		served := make(chan struct{})
		go func() {
			defer close(served)
			s.handler.ServeHTTP(sink, request)
			_, _ = sink.Unflushed.WriteTo(sink.GoingStreamSink)
		}()
		testwait.Receive(t, "the start of the stream", sink.Started)
		return sink, served
	}
	rewriting := func(t *testing.T, tracer pgx.QueryTracer, address string) (stream, string) {
		t.Helper()
		hold, _ := apitest.HeldReply(t)
		rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Tracer: tracer, Rules: []modeltest.Rule{{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), Hold: hold}}}})
		id := rig.Ask(apitest.RewriteQuestion)
		rig.Rewrite(id)
		apitest.WaitUntil(t, "the model's call, before which the run clears its draft", func() bool { return len(rig.RewriteRequests()) == 1 })
		return stream{rig.Served, rig.Handler, "/api/v2/asks/" + id + address, running(rig.Served, `select finished_at is null from ask_rewrites where ask_id = $1::uuid`, id)}, id
	}
	defining := func(t *testing.T, address string) stream {
		t.Helper()
		hold, _ := apitest.HeldReply(t)
		rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Rules: []modeltest.Rule{{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[]}`, Hold: hold}}}})
		created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions",
			map[string]any{"ask_id": rig.Ask("The store keeps the deploy record."), "words": []string{"store"}}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("Define POST = %d %s, want 201", created.Code, created.Body)
		}
		id := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, created).ID
		return stream{rig.Served, rig.Handler, "/api/v2/definitions/" + id + address, running(rig.Served, `select finished_at is null from definitions where id = $1`, id)}
	}
	const runFrames = "select sequence, name, data from going_run_events"

	tested := map[string]bool{}

	for _, row := range []struct {
		name  string
		start func(t *testing.T, reads *atomic.Int64) stream
	}{
		{"a definition's", func(t *testing.T, _ *atomic.Int64) stream { return defining(t, "") }},
		{"a definition's, at its replaced address", func(t *testing.T, _ *atomic.Int64) stream { return defining(t, "/stream") }},
		{"a rewrite's", func(t *testing.T, _ *atomic.Int64) stream {
			s, _ := rewriting(t, nil, "/rewrite")
			return s
		}},
		{"a rewrite's, at its replaced address", func(t *testing.T, _ *atomic.Int64) stream {
			s, _ := rewriting(t, nil, "/rewrites/stream")
			return s
		}},
		{"an answer's", func(t *testing.T, _ *atomic.Int64) stream {
			s, _ := answer(t, testserver.TestServerOptions{})
			return s
		}},
		{"a quiet command run's", func(t *testing.T, reads *atomic.Int64) stream {
			held := apitest.NewHeldStatement(t, runFrames)
			held.When = func(context.Context, *pgx.Conn) bool { reads.Add(1); return false }
			s, _ := commandRun(t, testserver.TestServerOptions{Tracer: held})
			return s
		}},
		{"an answer's, at its own address", func(t *testing.T, _ *atomic.Int64) stream {
			s, id := answer(t, testserver.TestServerOptions{})
			s.path = "/api/v2/assistant-runs/" + id
			return s
		}},
		{"a quiet command run's, at its own address", func(t *testing.T, reads *atomic.Int64) stream {
			held := apitest.NewHeldStatement(t, runFrames)
			held.When = func(context.Context, *pgx.Conn) bool { reads.Add(1); return false }
			s, id := commandRun(t, testserver.TestServerOptions{Tracer: held})
			s.path = "/api/v2/assistant-runs/" + id
			return s
		}},
	} {
		tested[row.name] = true
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int64
			s := row.start(t, &reads)
			if matched, err := path.Match("/api/v[12]"+strings.ReplaceAll(apitest.EventStreamsAsked[row.name], "{id}", "*"), s.path); !matched || err != nil {
				t.Fatalf("the row opens %s, want the route eventStreamsAsked names for it, %q (%v)", s.path, apitest.EventStreamsAsked[row.name], err)
			}
			signIn := endable(s)
			sink, served := open(t, s, signIn, func() {})
			admitted := signIn.asked.Load()
			apitest.WaitUntil(t, "three checks of the stream's caller, besides one for each read of a command run", func() bool {
				return signIn.asked.Load()-admitted-reads.Load() >= 3
			})
			select {
			case <-served:
				t.Fatalf("the stream ended while its caller was signed in, having sent %q", sink.Text())
			default:
			}

			signIn.ended.Store(true)
			testwait.Receive(t, "the stream to end once its caller's sign-in had", served)
			if !s.running(t) {
				t.Error("the stream's run had ended too, so the row does not show what ended the stream")
			}
			if sent := sink.Text(); strings.Contains(sent, "event: end") {
				t.Errorf("the stream sent %q, want no end of a run that goes on", sent)
			}
		})
	}

	if rows, asked := slices.Sorted(maps.Keys(tested)), slices.Sorted(maps.Keys(apitest.EventStreamsAsked)); !slices.Equal(rows, asked) {
		t.Errorf("the rows open the streams %q, want one for each of eventStreamsAsked, %q", rows, asked)
	}

	for _, row := range []struct {
		name  string
		start func(t *testing.T, options testserver.TestServerOptions) (stream, string)
		waits int
	}{
		{"an answer's, in time", answer, 1},
		{"a quiet command run's, in time", commandRun, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			waits := clocktest.New(time.Now())
			s, _ := row.start(t, testserver.TestServerOptions{GoingStreamPollClock: waits})
			signIn := endable(s)
			_, served := open(t, s, signIn, func() {})
			waits.AwaitArmed(t, "the stream's waits, its next question's among them", row.waits)
			signIn.ended.Store(true)
			waits.Advance(apitest.RevokedWithin - apitest.BrokerAnswerHolds())
			testwait.Receive(t, "the stream to end at a question within that time", served)
		})
	}

	t.Run("a command run's, whose read of a frame outlasts it", func(t *testing.T) {
		t.Parallel()
		held := apitest.NewHeldStatement(t, runFrames)
		s, id := commandRun(t, testserver.TestServerOptions{Tracer: held})
		var read atomic.Bool
		held.When = func(context.Context, *pgx.Conn) bool { return read.Swap(true) }
		signIn := endable(s)
		sink, served := open(t, s, signIn, func() {})
		admitted := signIn.asked.Load()
		apitest.WaitUntil(t, "a check of the stream's caller, which follows the stream's first read of its run", func() bool { return signIn.asked.Load() > admitted })
		held.Armed.Store(true)
		if err := goingrun.Stop(t.Context(), api.ServerDepsForTest(s.served).Store.Pool, id, model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{}}, apigoing.GoingStoppedByPersonForTest); err != nil {
			t.Fatalf("stop the run: %v", err)
		}
		api.ServerGoingRunEventsForTest(s.served).NotifyRunChanged(id)
		testwait.Receive(t, "the stream's read of the run's end", held.Reached)
		signIn.ended.Store(true)
		held.Let()
		testwait.Receive(t, "the stream to end", served)
		if sent := sink.Text(); sent != "" {
			t.Errorf("the stream sent %q to a caller whose sign-in had ended, want nothing", sent)
		}
	})

	for _, row := range []struct{ name, address string }{
		{"", "/rewrite"}, {", at its replaced address", "/rewrites/stream"},
	} {
		t.Run("a rewrite's, whose read of its draft outlasts it"+row.name, func(t *testing.T) {
			t.Parallel()
			held := apitest.NewHeldStatement(t, "then r.draft end, running")
			s, id := rewriting(t, held, row.address)
			var started time.Time
			if err := api.ServerDepsForTest(s.served).Store.Pool.QueryRow(t.Context(), `update ask_rewrites set draft = 'The ferry left.' where ask_id = $1::uuid returning started_at`, id).Scan(&started); err != nil {
				t.Fatalf("store the draft: %v", err)
			}
			s.path += "?at=" + url.QueryEscape(started.Format(time.RFC3339Nano))
			signIn := endable(s)
			held.Armed.Store(true)
			sink, served := open(t, s, signIn, func() {})
			testwait.Receive(t, "the stream's read of the draft", held.Reached)
			signIn.ended.Store(true)
			held.Let()
			testwait.Receive(t, "the stream to end", served)
			if sent := sink.Text(); sent != "" {
				t.Errorf("the stream sent %q to a caller whose sign-in had ended, want nothing", sent)
			}
		})
	}

	stoppedDefine := func(t *testing.T, tracer pgx.QueryTracer) (stream, *testserver.RewriteRig, string) {
		t.Helper()
		rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Tracer: tracer, Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
		id := rig.StoppedDefinition()
		return stream{served: rig.Served, handler: rig.Handler, path: "/api/v2/definitions/" + id}, rig, id
	}

	t.Run("a definition's, whose claim of its stopped run waits for a lock", func(t *testing.T) {
		t.Parallel()
		s, rig, id := stoppedDefine(t, nil)
		pool := api.ServerDepsForTest(s.served).Store.Pool
		const draft = `{"definitions":[{"words":"store","meaning":"The first run's words."}]}`
		if _, err := pool.Exec(t.Context(), `update definitions set heartbeat_at = now() + interval '1 hour', draft = $2::jsonb where id = $1::uuid`, id, draft); err != nil {
			t.Fatalf("give the run a live heartbeat and a draft: %v", err)
		}
		signIn := endable(s)
		var first sync.Once
		draftSent, runStopped := make(chan struct{}), make(chan struct{})
		sink, served := open(t, s, signIn, func() {
			first.Do(func() {
				close(draftSent)
				select {
				case <-runStopped:
				case <-t.Context().Done():
				}
			})
		})
		testwait.Receive(t, "the stream's frame of the live run's draft", draftSent)
		if _, err := pool.Exec(t.Context(), `update definitions set heartbeat_at = started_at where id = $1::uuid`, id); err != nil {
			t.Fatalf("stop the run: %v", err)
		}
		holder := rig.HeldDefinition(id)
		close(runStopped)
		storetest.WaitForLockWaiters(t, holder, 1)
		asked := signIn.asked.Load()
		apitest.WaitUntil(t, "three questions of the stream while its claim waits", func() bool { return signIn.asked.Load() >= asked+3 })
		signIn.ended.Store(true)
		testwait.Receive(t, "the stream to end while its claim waits", served)
		if sent := sink.Text(); strings.Count(sent, "event: ") != 1 || !strings.Contains(sent, "The first run's words.") {
			t.Errorf("the stream sent %q while its claim waited, want no more than the draft it had sent: a null says that a new attempt started", sent)
		}
		if waiting, err := storetest.LockWaiters(t.Context(), holder); err != nil || waiting != 1 {
			t.Errorf("%d claims wait for the lock once the stream ended (%v), want the one that its first read of the stopped run started", waiting, err)
		}
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatalf("let the claim go on: %v", err)
		}
		testwait.Returns(t, "the claim and its run to end", api.ServerDetachedForTest(s.served).Wait)
	})

	t.Run("a definition's, before it claims its stopped run", func(t *testing.T) {
		t.Parallel()
		held := apitest.NewHeldStatement(t, "select draft, "+graphkit.PendingDefinition)
		s, rig, id := stoppedDefine(t, held)
		signIn := endable(s)
		held.Armed.Store(true)
		_, served := open(t, s, signIn, func() {})
		testwait.Receive(t, "the stream's read of the stopped run", held.Reached)
		signIn.ended.Store(true)
		held.Let()
		testwait.Receive(t, "the stream to end", served)
		testwait.Returns(t, "a run that should not have started", api.ServerDetachedForTest(s.served).Wait)
		if attempts := rig.DefinitionAttempts(id); attempts != 1 {
			t.Errorf("the stream counted attempt %d of the run for a caller whose sign-in had ended, want none past the first", attempts)
		}
	})

	answerWithFrames := func(t *testing.T) stream {
		t.Helper()
		s, id := answer(t, testserver.TestServerOptions{})
		for _, frame := range []going.Event{going.Text("The ferry"), going.Text(" left."), going.End(3, 0)} {
			if _, err := apigoing.AppendGoingEventForTest(t.Context(), api.ServerDepsForTest(s.served).Store.Pool, id, frame); err != nil {
				t.Fatalf("store the frame: %v", err)
			}
		}
		return s
	}
	for _, row := range []struct {
		name   string
		start  func(t *testing.T) stream
		header http.Header
	}{
		{"an answer's, during a frame's write", answerWithFrames, nil},
		{"an answer's with trees, during a frame's write", answerWithFrames, http.Header{"Dispatch-Trees": {"1"}}},
		{"a command run's, during a frame's write", func(t *testing.T) stream {
			s, id := commandRun(t, testserver.TestServerOptions{})
			say(t, s, id, "The ferry", " left.")
			return s
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := row.start(t)
			signIn := endable(s)
			sink, served := open(t, s, signIn, func() { signIn.ended.Store(true) }, row.header)
			testwait.Receive(t, "the stream to end", served)
			if sent := sink.Text(); strings.Count(sent, "event: ") != 1 || !strings.Contains(sent, "The ferry") || strings.Contains(sent, "text_tree") {
				t.Errorf("the stream sent %q, want its first text frame alone, with no ending or answer tree", sent)
			}
		})
	}

	t.Run("a withdrawn answer's, during the write of its ending", func(t *testing.T) {
		t.Parallel()
		ending := apitest.NewHeldStatement(t, apigoing.GoingNextFrameForTest)
		ending.When = func(context.Context, *pgx.Conn) bool { return false }
		s, id := answer(t, testserver.TestServerOptions{Tracer: ending})
		issue := apitest.CreateInteractionIssue(t, s.handler, "LATE", "What the answer reads", "The issue the comment is on.")
		const words = "The ferry left."
		comment := apitest.CreateThreadComment(t, s.handler, issue.Key, map[string]any{"body": words}, "alice")
		given := going.Hit{Kind: "comment", ID: comment.ID}
		if err := api.ServerRecordGoingSourcesForTest(s.served, t.Context(), id, []going.Hit{given}, map[string]going.Body{given.Key(): {Passage: words}}, nil); err != nil {
			t.Fatalf("record the comment as given to the run: %v", err)
		}
		apitest.DeleteThreadComment(t, s.handler, comment.ID, "alice")
		signIn := endable(s)
		ending.When = func(context.Context, *pgx.Conn) bool { signIn.ended.Store(true); return false }

		sink, served := open(t, s, signIn, func() {})
		testwait.Receive(t, "the stream to end", served)
		if !signIn.ended.Load() {
			t.Fatal("the stream ended without writing its run's ending, so the row does not show what it sends after")
		}
		if sent := sink.Text(); sent != "" {
			t.Errorf("the stream sent %q to a caller whose sign-in had ended, want nothing", sent)
		}
	})

	t.Run("a command run's, once its token lost a project", func(t *testing.T) {
		t.Parallel()
		verifies := clocktest.New(time.Now())
		rig := testserver.NewBrokerTokenRig(t, func(options *ciphertoken.Options) { options.Now = verifies.Now })
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-that-loses-a-project"
		listing := apitest.LiveNamedToken(caller.Jkt)
		listing.ProjectScope, listing.Projects = cipheroauth.ProjectScopePerson, []string{"KEPT", "LOST"}
		rig.Broker.Says(token, listing)
		run := apitest.StartCommandBarRun(t, rig.Handler, apitest.BrokerTestPerson)
		var passed atomic.Int64
		(*api.ServerBrokerTokenCheckForTest(rig.Served)) = func(r *http.Request) error {
			err := api.ServerBrokerTokenStillLiveForTest(rig.Served, r)
			if err == nil {
				passed.Store(rig.Broker.Count())
			}
			return err
		}
		sink := &apitest.StartedSink{GoingStreamSink: &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 1)}, Started: make(chan struct{}), Wrote: func() {}}
		request := caller.Presenting(t, http.MethodGet, apitest.CommandBarRuns+"/"+run+"/events", token, nil).WithContext(t.Context())
		served := make(chan struct{})
		go func() {
			defer close(served)
			rig.Handler.ServeHTTP(sink, request)
		}()
		testwait.Receive(t, "the start of the stream", sink.Started)
		renewed := func() func() bool {
			asked := rig.Broker.Count()
			verifies.Advance(apitest.BrokerAnswerHolds())
			return func() bool { return passed.Load() > asked }
		}
		for range 2 {
			apitest.WaitUntil(t, "a check of the open stream to pass on a new answer", renewed())
		}

		lost := listing
		lost.Projects, lost.IssuedProjects = []string{"KEPT"}, listing.Projects
		rig.Broker.Says(token, lost)
		stands := renewed()
		apitest.WaitUntil(t, "the open stream to end or to pass a check", func() bool { return apitest.Ended(served) || stands() })
		if !apitest.Ended(served) {
			t.Fatal("the stream is open after a check whose answer told of the loss")
		}
		if !running(rig.Served, `select state = 'queued' from going_runs where id = $1::uuid`, run)(t) {
			t.Error("the stream's run had ended too, so the row does not show what ended the stream")
		}
	})

	t.Run("a command run's, before its keepalive", func(t *testing.T) {
		t.Parallel()
		const write = apigoing.GoingRunCallerCheckForTest / 2
		waits := clocktest.New(time.Now())
		s, id := commandRun(t, testserver.TestServerOptions{GoingStreamPollClock: waits})
		say(t, s, id, "The ferry")
		signIn := endable(s)
		due := waits.Now().Add(apigoing.GoingRunStreamIdleForTest)
		sink, served := open(t, s, signIn, func() { waits.Advance(write) })
		waits.AwaitArmedAt(t, "the keepalive, counted from the end of the frame's write,", due.Add(write))
		waits.Set(due.Add(-write))
		waits.AwaitArmedCountAt(t, "the last checks before the keepalive", due, 2)
		waits.Set(due)
		waits.AwaitArmed(t, "the keepalive and the checks after it", 3)
		signIn.ended.Store(true)
		waits.Set(due.Add(write))
		testwait.Receive(t, "the stream to end", served)
		if sent := sink.Text(); strings.Contains(sent, "keepalive") || !strings.Contains(sent, "The ferry") {
			t.Errorf("the stream sent %q, want the run's frame alone: its caller's sign-in had ended before the keepalive", sent)
		}
	})
}
