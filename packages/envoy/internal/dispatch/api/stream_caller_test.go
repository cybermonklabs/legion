package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// endableSignIn is a deployment's sign-in until ended, and one that signs nobody in from then on.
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

// startedSink is a stream's client that knows once the stream has started: a draft's stream sends
// nothing before its run's first words.
type startedSink struct {
	*goingStreamSink
	started chan struct{}
}

func (s *startedSink) WriteHeader(int) { close(s.started) }

// An event stream asks for its caller's sign-in again and again, also while its run says nothing,
// and ends once the sign-in has: the run goes on, and the stream says nothing more. A
// frame whose read outlasted the sign-in is not sent.
//
// Controls: a stream that asks nothing is open until its run ends; the command run's stream that
// asks at its passes alone, goingRunStreamCheck apart, never asks more often than it reads its run;
// and one that asks before its read alone sends the frame.
func TestAnEventStreamEndsOnceItsCallersSignInDoes(t *testing.T) {
	t.Parallel()
	type stream struct {
		served  *server
		handler http.Handler
		path    string
		running func(t *testing.T) bool
		// reads counts a command run's reads by its stream, which waits longer between them than a
		// credential that has ended may go on working.
		reads *atomic.Int64
	}
	running := func(served *server, query string, args ...any) func(*testing.T) bool {
		return func(t *testing.T) bool {
			t.Helper()
			var going bool
			if err := served.deps.Store.Pool.QueryRow(t.Context(), query, args...).Scan(&going); err != nil {
				t.Fatalf("read whether the run goes on: %v", err)
			}
			return going
		}
	}
	commandRun := func(t *testing.T) (stream, *heldStatement) {
		t.Helper()
		var reads atomic.Int64
		held := newHeldStatement(t, "select sequence, name, data from going_run_events")
		held.when = func(context.Context, *pgx.Conn) bool { return reads.Add(1) > 1 }
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: held})
		run := startCommandBarRun(t, handler, "alice")
		return stream{served, handler, commandBarRuns + "/" + run + "/events", running(served, `select state = 'queued' from going_runs where id = $1::uuid`, run), &reads}, held
	}
	open := func(t *testing.T, s stream) (*endableSignIn, *startedSink, <-chan struct{}) {
		t.Helper()
		signIn := &endableSignIn{Identity: s.served.deps.Identity}
		s.served.deps.Identity = signIn
		sink := &startedSink{&goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 1)}, make(chan struct{})}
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
			return stream{rig.served, rig.handler, "/api/v2/definitions/" + id + "/stream", running(rig.served, `select finished_at is null from definitions where id = $1`, id), nil}
		}},
		{"a rewrite's", func(t *testing.T) stream {
			hold, _ := heldReply(t)
			rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{rules: []modeltest.Rule{{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t), Hold: hold}}}})
			id := rig.ask(rewriteQuestion)
			rig.rewrite(id)
			return stream{rig.served, rig.handler, "/api/v1/asks/" + id + "/rewrites/stream", running(rig.served, `select finished_at is null from ask_rewrites where ask_id = $1::uuid`, id), nil}
		}},
		{"an answer's", func(t *testing.T) stream {
			handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{})
			run, err := directServer(deps).recordGoingRequest(t.Context(), goingAsker, "", "what drifted?")
			if err != nil {
				t.Fatalf("record the run: %v", err)
			}
			return stream{served, handler, "/api/v2/going-requests/" + run.ID + "/stream", running(served, `select ends_at > now() from going_requests where id = $1`, run.ID), nil}
		}},
		{"a quiet command run's", func(t *testing.T) stream {
			s, _ := commandRun(t)
			return s
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := row.start(t)
			signIn, sink, served := open(t, s)
			admitted := signIn.asked.Load()
			waitUntil(t, "three checks of the stream's caller, beside each that came with a read of a command run", func() bool {
				asked := signIn.asked.Load() - admitted
				if s.reads != nil {
					asked -= s.reads.Load()
				}
				return asked >= 3
			})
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
		s, held := commandRun(t)
		signIn, sink, served := open(t, s)
		waitUntil(t, "the stream's first read of its run", func() bool { return s.reads.Load() > 0 })
		held.armed.Store(true)
		id := strings.Split(s.path, "/")[4]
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
}
