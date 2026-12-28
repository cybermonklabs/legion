package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type endableSignIn struct {
	identity.Identity
	asked atomic.Int64
	ended atomic.Bool
}

func (e *endableSignIn) Login(r *http.Request) (string, error) {
	e.asked.Add(1)
	if e.ended.Load() {
		return "", identity.ErrNoIdentity
	}
	return e.Identity.Login(r)
}

type startedSink struct {
	*goingStreamSink
	started chan struct{}
	wrote   func()
}

func (s *startedSink) WriteHeader(int) { close(s.started) }

func (s *startedSink) Write(p []byte) (int, error) {
	defer s.wrote()
	return s.goingStreamSink.Write(p)
}

// An event stream asks for its caller's sign-in again and again, also while its run says nothing,
// and ends once the sign-in has: the run goes on, and the stream says nothing more. A frame whose
// read outlasted the sign-in is not sent, nor is one that follows, in the same read, the frame
// during whose write the sign-in ended: a client holds that write for as long as it reads nothing.
//
// Controls: a stream that asks nothing is open until its run ends; the command run's stream that
// asks before its frames alone never asks while its run says nothing; one that asks before its read
// alone sends the frame; and one that asks once for all the frames of a read sends them all.
func TestAnEventStreamEndsOnceItsCallersSignInDoes(t *testing.T) {
	t.Parallel()
	type stream struct {
		served  *server
		handler http.Handler
		path    string
		running func(t *testing.T) bool
	}
	running := func(served *server, query string, args ...any) func(*testing.T) bool {
		return func(t *testing.T) bool {
			t.Helper()
			var goesOn bool
			if err := served.deps.Store.Pool.QueryRow(t.Context(), query, args...).Scan(&goesOn); err != nil {
				t.Fatalf("read whether the run goes on: %v", err)
			}
			return goesOn
		}
	}
	answer := func(t *testing.T) (stream, string) {
		t.Helper()
		handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{})
		run, err := directServer(deps).recordGoingRequest(t.Context(), goingAsker, "", "what drifted?")
		if err != nil {
			t.Fatalf("record the run: %v", err)
		}
		return stream{served, handler, "/api/v2/going-requests/" + run.ID + "/stream", running(served, `select ends_at > now() from going_requests where id = $1`, run.ID)}, run.ID
	}
	commandRun := func(t *testing.T, options testServerOptions) (stream, string) {
		t.Helper()
		handler, _, _, served := newRegisteredTestServer(t, options)
		run := startCommandBarRun(t, handler, "alice")
		return stream{served, handler, commandBarRuns + "/" + run + "/events", running(served, `select state = 'queued' from going_runs where id = $1::uuid`, run)}, run
	}
	open := func(t *testing.T, s stream, wrote func(*endableSignIn)) (*endableSignIn, *startedSink, <-chan struct{}) {
		t.Helper()
		signIn := &endableSignIn{Identity: s.served.deps.Identity}
		s.served.deps.Identity = signIn
		sink := &startedSink{&goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 1)}, make(chan struct{}), func() { wrote(signIn) }}
		request := httptest.NewRequest(http.MethodGet, s.path, nil)
		request.Header.Set(identity.UserHeader, "alice")
		served := make(chan struct{})
		go func() {
			defer close(served)
			s.handler.ServeHTTP(sink, request)
		}()
		testwait.Receive(t, "the start of the stream", sink.started)
		return signIn, sink, served
	}
	reads := func(*endableSignIn) {}

	for _, row := range []struct {
		name  string
		start func(t *testing.T) stream
	}{
		{"a definition's", func(t *testing.T) stream {
			hold, _ := heldReply(t)
			rig := newRewriteRigWith(t, nil, rewriteRigOptions{rules: []modeltest.Rule{{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[]}`, Hold: hold}}}})
			created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions",
				map[string]any{"ask_id": rig.ask("The store keeps the deploy record."), "words": []string{"store"}}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("Define POST = %d %s, want 201", created.Code, created.Body)
			}
			id := decodeBody[definitionRead](t, created).ID
			return stream{rig.served, rig.handler, "/api/v2/definitions/" + id + "/stream", running(rig.served, `select finished_at is null from definitions where id = $1`, id)}
		}},
		{"a rewrite's", func(t *testing.T) stream {
			hold, _ := heldReply(t)
			rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{rules: []modeltest.Rule{{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t), Hold: hold}}}})
			id := rig.ask(rewriteQuestion)
			rig.rewrite(id)
			return stream{rig.served, rig.handler, "/api/v1/asks/" + id + "/rewrites/stream", running(rig.served, `select finished_at is null from ask_rewrites where ask_id = $1::uuid`, id)}
		}},
		{"an answer's", func(t *testing.T) stream {
			s, _ := answer(t)
			return s
		}},
		{"a quiet command run's", func(t *testing.T) stream {
			s, _ := commandRun(t, testServerOptions{})
			return s
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := row.start(t)
			signIn, sink, served := open(t, s, reads)
			admitted := signIn.asked.Load()
			waitUntil(t, "three checks of the stream's caller", func() bool { return signIn.asked.Load()-admitted >= 3 })
			select {
			case <-served:
				t.Fatalf("the stream ended while its caller was signed in, having sent %q", sink.text())
			default:
			}

			signIn.ended.Store(true)
			testwait.Receive(t, "the stream to end once its caller's sign-in had", served)
			if !s.running(t) {
				t.Error("the stream's run had ended too, so the row does not show what ended the stream")
			}
			if sent := sink.text(); strings.Contains(sent, "event: end") {
				t.Errorf("the stream sent %q, want no end of a run that goes on", sent)
			}
		})
	}

	t.Run("a command run's, whose read of a frame outlasts it", func(t *testing.T) {
		t.Parallel()
		held := newHeldStatement(t, "select sequence, name, data from going_run_events")
		s, id := commandRun(t, testServerOptions{tracer: held})
		var read atomic.Bool
		held.when = func(context.Context, *pgx.Conn) bool { return read.Swap(true) }
		signIn, sink, served := open(t, s, reads)
		admitted := signIn.asked.Load()
		waitUntil(t, "a check of the stream's caller, which follows the stream's first read of its run", func() bool { return signIn.asked.Load() > admitted })
		held.armed.Store(true)
		if err := goingrun.Stop(t.Context(), s.served.deps.Store.Pool, id, "alice", goingStoppedByPerson); err != nil {
			t.Fatalf("stop the run: %v", err)
		}
		s.served.goingRunEvents.NotifyRunChanged(id)
		testwait.Receive(t, "the stream's read of the run's end", held.reached)
		signIn.ended.Store(true)
		held.let()
		testwait.Receive(t, "the stream to end", served)
		if sent := sink.text(); sent != "" {
			t.Errorf("the stream sent %q to a caller whose sign-in had ended, want nothing", sent)
		}
	})

	for _, row := range []struct {
		name  string
		start func(t *testing.T) stream
	}{
		{"an answer's, during a frame's write", func(t *testing.T) stream {
			s, id := answer(t)
			for _, text := range []string{"The ferry", " left."} {
				if _, err := appendGoingEvent(t.Context(), s.served.deps.Store.Pool, id, going.Text(text)); err != nil {
					t.Fatalf("store the frame %q: %v", text, err)
				}
			}
			return s
		}},
		{"a command run's, during a frame's write", func(t *testing.T) stream {
			s, id := commandRun(t, testServerOptions{})
			pool := s.served.deps.Store.Pool
			lease, err := goingrun.Claim(t.Context(), pool, "worker", 1)
			if err != nil || lease == nil || lease.ID != id {
				t.Fatalf("claim the run: %+v, %v", lease, err)
			}
			if _, err := goingrun.Append(t.Context(), pool, id, lease.LeaseToken, []goingrun.Frame{
				{Name: "text", Data: []byte(`{"text":"The ferry"}`)}, {Name: "text", Data: []byte(`{"text":" left."}`)},
			}); err != nil {
				t.Fatalf("store the frames: %v", err)
			}
			return s
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, sink, served := open(t, row.start(t), func(signIn *endableSignIn) { signIn.ended.Store(true) })
			testwait.Receive(t, "the stream to end", served)
			if sent := sink.text(); strings.Count(sent, "event: ") != 1 || !strings.Contains(sent, "The ferry") {
				t.Errorf("the stream sent %q, want the first of its two frames alone", sent)
			}
		})
	}
}
