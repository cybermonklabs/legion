package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"context"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// interruptTestSession is the session the stop route's rows and the route tour ask to stop a
// turn.
const interruptTestSession = "6aa5f170-2fe7-4444-a65a-01da43530be1"

// plannerSessionID is the session whose conversation the agent views and the history route's
// tests watch: an agent view names a session uuid. Both builds' tests name it (the route tour, the
// read drive and the no-reach table), so it is declared here and not beside the live view's tests,
// which only the testhooks build compiles.
const plannerSessionID = "01a0e090-4848-7473-acc5-fc96e6a646d3"

// tourAgentStream is the agent relay the route tour serves. interruptTestSession answers a stop
// "nothing_to_stop", and plannerSessionID answers the history cursor tourHistoryCursor with an
// empty page; every other session, and every other ask, answers as a session nobody listens for
// does, as agentstream.Memory answers one it holds no answer for. The tour runs in both builds and
// Memory builds only under testhooks, so the tour has a relay of its own.
type tourAgentStream struct{}

func (tourAgentStream) Subscribe(string, func(agentstream.Frame)) (func(), error) {
	return func() {}, nil
}

func (tourAgentStream) Replay(context.Context, string) (agentstream.Frame, error) {
	return nil, agentstream.ErrNoResponder
}

func (tourAgentStream) History(_ context.Context, sessionID, before string) (agentstream.Frame, error) {
	if sessionID != plannerSessionID || before != tourHistoryCursor {
		return nil, agentstream.ErrNoResponder
	}
	return agentstream.Frame(tourHistoryPage), nil
}

// tourHistoryCursor and tourHistoryPage are the one earlier page the tour's relay answers: the
// cursor the history route's step asks for, and the empty page plannerSessionID answers it with.
const (
	tourHistoryCursor = "probe"
	tourHistoryPage   = `{"v":1,"kind":"history","session_id":"` + plannerSessionID + `","frames":[]}`
)

func (tourAgentStream) Interrupt(send, _ context.Context, sessionID, _ string) (agentstream.Frame, error) {
	if err := send.Err(); err != nil {
		return nil, err
	}
	if sessionID != interruptTestSession {
		return nil, agentstream.ErrNoResponder
	}
	return agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`), nil
}

func (tourAgentStream) Watch(string) error { return nil }

// Disconnected answers as a source with no connection to lose does, as agentstream.Memory does.
func (tourAgentStream) Disconnected() <-chan struct{} { return nil }

// tourIssue is an issue a fixture made: its key and its spec's document.
type tourIssue struct {
	Key      string `json:"key"`
	Document string `json:"primary_artifact_id"`
}

// tourSourceMap is the one source map the tour's store of the dashboard builds' files holds, under
// source-maps/<it>, as a build that published the chunk /assets/index-tour.js stored it.
const tourSourceMap = "index-tour.js.map"

// tourSession is the session the fixtures' agent writes as.
const tourSession = "session-tour-0123456789"

// tourRecipient is the one session the tour's listener delivers to (tourDeliveryListener): live,
// advertising every mode, so a message, a mention or a broadcast sent to it settles sent, and the
// replies and the accept it writes as a bearer answer the attempts it was sent.
const tourRecipient = "session-tour-recipient"

// tourDeliveryListener is the Envoy listener the tour's server is pointed at: the fake listener at
// upstream (newFakeListener), which answers the interests and the session list, with the
// routes a delivery takes answered in front of it - GET /v1/registry/<id>, which holds
// tourRecipient alone and answers every other session 404 "no live session", and POST
// /v1/messages/send, which takes every send.
func tourDeliveryListener(t *testing.T, upstream string) string {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("read the fake listener's URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	recipients := `[{"session_id":"` + tourRecipient + `","title":"tour recipient","dir":"/w/tour","machine_id":"m1",` +
		`"roles":[],"capabilities":["aside","btw","steer"]}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecord(t, w, recipients, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			WriteJSON(w, http.StatusOK, map[string]string{"event_id": "tour-envelope-" + uuid.NewString(), "recipient": tourRecipient})
		default:
			forward.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

// tourGitHub is GitHub as the tour fakes it: each method and path a step's setup tells it to
// answer, and 404 for every other, as GitHub answers a repository it does not show the App.
type tourGitHub struct {
	mu      sync.Mutex
	answers map[string]http.HandlerFunc
}

// answer tells GitHub to answer method and path with handler from now on.
func (g *tourGitHub) answer(method, path string, handler http.HandlerFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[method+" "+path] = handler
}

func (g *tourGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	handler, ok := g.answers[r.Method+" "+r.URL.Path]
	g.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	handler(w, r)
}

// tourSecretsBroker is the secrets broker the credential pages relay to: each method and path
// answered as a step's setup tells it, 200 {"ok":true} otherwise, and every call counted by method
// and path, so a test can tell one relay from two.
type tourSecretsBroker struct {
	server  *httptest.Server
	mu      sync.Mutex
	answers map[string]tourBrokerAnswer
	calls   map[string]int
}

// tourBrokerAnswer is a status and a JSON body the fake broker answers with.
type tourBrokerAnswer struct {
	Status int
	Body   string
}

func newTourSecretsBroker(t *testing.T) *tourSecretsBroker {
	t.Helper()
	broker := &tourSecretsBroker{answers: map[string]tourBrokerAnswer{}, calls: map[string]int{}}
	broker.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		broker.mu.Lock()
		broker.calls[route]++
		answer, ok := broker.answers[route]
		broker.mu.Unlock()
		if !ok {
			answer = tourBrokerAnswer{Status: http.StatusOK, Body: `{"ok":true}`}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.Status)
		_, _ = io.WriteString(w, answer.Body)
	}))
	testcleanup.Add(t, broker.server.Close)
	return broker
}

// answer tells the broker to answer method and path with status and body from now on.
func (b *tourSecretsBroker) answer(method, path string, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answers[method+" "+path] = tourBrokerAnswer{Status: status, Body: string(encoded)}
}

// callsTo is how many times Dispatch has called method and path.
func (b *tourSecretsBroker) callsTo(method, path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[method+" "+path]
}
