//go:build testhooks

package rest_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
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

type startedSink struct {
	*apitest.GoingStreamSink
	started    chan struct{}
	wrote      func()
	headerHeld bool
	unflushed  bytes.Buffer
}

func (s *startedSink) WriteHeader(int) {
	s.headerHeld = true
	close(s.started)
}

func (s *startedSink) Write(p []byte) (int, error) {
	defer s.wrote()
	return s.unflushed.Write(p)
}

func (s *startedSink) Flush() {
	s.headerHeld = false
	_, _ = s.unflushed.WriteTo(s.GoingStreamSink)
	s.GoingStreamSink.Flush()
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
// first question; and an answer's or a command run's that asks every three seconds outlives a
// broker token's revoke by more than revokedWithin.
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
	open := func(t *testing.T, s stream, signIn *endableSignIn, wrote func()) (*startedSink, <-chan struct{}) {
		t.Helper()
		sink := &startedSink{GoingStreamSink: &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 1)}, started: make(chan struct{}), wrote: wrote}
		signIn.asking = func() {
			if held := sink.unflushed.String(); held != "" || sink.headerHeld {
				t.Errorf("the stream asks for its caller while it holds %q (its header too: %t), written and not flushed", held, sink.headerHeld)
			}
		}
		request := httptest.NewRequest(http.MethodGet, s.path, nil)
		request.Header.Set(identity.UserHeader, "alice")
		served := make(chan struct{})
		go func() {
			defer close(served)
			s.handler.ServeHTTP(sink, request)
		}()
		testwait.Receive(t, "the start of the stream", sink.started)
		return sink, served
	}
	const runFrames = "select sequence, name, data from going_run_events"

	for _, row := range []struct {
		name  string
		start func(t *testing.T, reads *atomic.Int64) stream
	}{
		{"a definition's", func(t *testing.T, _ *atomic.Int64) stream {
			hold, _ := apitest.HeldReply(t)
			rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Rules: []modeltest.Rule{{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[]}`, Hold: hold}}}})
			created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/definitions",
				map[string]any{"ask_id": rig.Ask("The store keeps the deploy record."), "words": []string{"store"}}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("Define POST = %d %s, want 201", created.Code, created.Body)
			}
			id := apitest.DecodeBody[core.DefinitionReadForTest](t, created).ID
			return stream{rig.Served, rig.Handler, "/api/v2/definitions/" + id + "/stream", running(rig.Served, `select finished_at is null from definitions where id = $1`, id)}
		}},
		{"a rewrite's", func(t *testing.T, _ *atomic.Int64) stream {
			hold, _ := apitest.HeldReply(t)
			rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Rules: []modeltest.Rule{{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), Hold: hold}}}})
			id := rig.Ask(apitest.RewriteQuestion)
			rig.Rewrite(id)
			return stream{rig.Served, rig.Handler, "/api/v1/asks/" + id + "/rewrites/stream", running(rig.Served, `select finished_at is null from ask_rewrites where ask_id = $1::uuid`, id)}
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
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int64
			s := row.start(t, &reads)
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
			waits.Advance(revokedWithin - apitest.BrokerAnswerHolds())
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
		if err := goingrun.Stop(t.Context(), api.ServerDepsForTest(s.served).Store.Pool, id, "alice", api.GoingStoppedByPersonForTest); err != nil {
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

	t.Run("a rewrite's, whose read of its draft outlasts it", func(t *testing.T) {
		t.Parallel()
		hold, _ := apitest.HeldReply(t)
		held := apitest.NewHeldStatement(t, "then r.draft end, running")
		rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Tracer: held, Rules: []modeltest.Rule{{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), Hold: hold}}}})
		id := rig.Ask(apitest.RewriteQuestion)
		rig.Rewrite(id)
		if tag, err := rig.Database.Pool.Exec(t.Context(), `update ask_rewrites set draft = 'The ferry left.' where ask_id = $1::uuid`, id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("store the draft: %v, %v", tag, err)
		}
		s := stream{served: rig.Served, handler: rig.Handler, path: "/api/v1/asks/" + id + "/rewrites/stream"}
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

	for _, row := range []struct {
		name  string
		start func(t *testing.T) stream
	}{
		{"an answer's, during a frame's write", func(t *testing.T) stream {
			s, id := answer(t, testserver.TestServerOptions{})
			for _, text := range []string{"The ferry", " left."} {
				if _, err := api.AppendGoingEventForTest(t.Context(), api.ServerDepsForTest(s.served).Store.Pool, id, going.Text(text)); err != nil {
					t.Fatalf("store the frame %q: %v", text, err)
				}
			}
			return s
		}},
		{"a command run's, during a frame's write", func(t *testing.T) stream {
			s, id := commandRun(t, testserver.TestServerOptions{})
			say(t, s, id, "The ferry", " left.")
			return s
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := row.start(t)
			signIn := endable(s)
			sink, served := open(t, s, signIn, func() { signIn.ended.Store(true) })
			testwait.Receive(t, "the stream to end", served)
			if sent := sink.Text(); strings.Count(sent, "event: ") != 1 || !strings.Contains(sent, "The ferry") {
				t.Errorf("the stream sent %q, want the first of its two frames alone", sent)
			}
		})
	}

	t.Run("a withdrawn answer's, during the write of its ending", func(t *testing.T) {
		t.Parallel()
		ending := apitest.NewHeldStatement(t, api.GoingNextFrameForTest)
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
		listing.ProjectScope, listing.Projects = ciphertoken.ProjectScopePerson, []string{"KEPT", "LOST"}
		rig.Broker.Says(token, listing)
		run := apitest.StartCommandBarRun(t, rig.Handler, apitest.BrokerTestPerson)
		sink := &startedSink{GoingStreamSink: &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 1)}, started: make(chan struct{}), wrote: func() {}}
		request := caller.Presenting(t, http.MethodGet, apitest.CommandBarRuns+"/"+run+"/events", token, nil).WithContext(t.Context())
		served := make(chan struct{})
		go func() {
			defer close(served)
			rig.Handler.ServeHTTP(sink, request)
		}()
		testwait.Receive(t, "the start of the stream", sink.started)
		for range 2 {
			asked := rig.Broker.Count()
			verifies.Advance(apitest.BrokerAnswerHolds())
			apitest.WaitUntil(t, "the open stream to ask the broker again", func() bool { return rig.Broker.Count() > asked })
		}

		lost := listing
		lost.Projects, lost.IssuedProjects = []string{"KEPT"}, listing.Projects
		rig.Broker.Says(token, lost)
		ended := func() bool {
			select {
			case <-served:
				return true
			default:
				return false
			}
		}
		for range 2 {
			asked := rig.Broker.Count()
			verifies.Advance(apitest.BrokerAnswerHolds())
			apitest.WaitUntil(t, "the open stream to end or to ask the broker again", func() bool { return ended() || rig.Broker.Count() > asked })
		}
		if !ended() {
			t.Fatal("the stream is open after a check whose answer told of the loss")
		}
		if !running(rig.Served, `select state = 'queued' from going_runs where id = $1::uuid`, run)(t) {
			t.Error("the stream's run had ended too, so the row does not show what ended the stream")
		}
	})

	t.Run("a command run's, before its keepalive", func(t *testing.T) {
		t.Parallel()
		const write = api.GoingRunCallerCheckForTest / 2
		waits := clocktest.New(time.Now())
		s, id := commandRun(t, testserver.TestServerOptions{GoingStreamPollClock: waits})
		say(t, s, id, "The ferry")
		signIn := endable(s)
		due := waits.Now().Add(api.GoingRunStreamIdleForTest)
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
