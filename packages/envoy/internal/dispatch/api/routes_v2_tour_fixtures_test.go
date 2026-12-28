package api

import (
	"context"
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

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	tourExclusionProject = "TOURROSTER"
	tourExclusionService = "roster-reader"
)

type stampedCIStamps struct{}

func (stampedCIStamps) Stamp(context.Context, string, string, string, string) (CIStamp, bool, error) {
	return CIStamp{VerifiedRev: 7, VerifiedStream: 11}, true, nil
}

type tourIssue struct {
	Key      string `json:"key"`
	Document string `json:"primary_artifact_id"`
}

const tourSourceMap = "index-tour.js.map"

const tourSession = "session-tour-0123456789"

const tourRecipient = "session-tour-recipient"

func tourDeliveryListener(t *testing.T, upstream string, moves *tourMoveRegistrations) string {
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
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") &&
			r.URL.Query().Get("view") == listenerwire.LiveMoveRegistrationView:
			moves.answer(w, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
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

type tourGitHub struct {
	mu      sync.Mutex
	answers map[string]http.HandlerFunc
}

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

type tourSecretsBroker struct {
	server  *httptest.Server
	mu      sync.Mutex
	answers map[string]tourBrokerAnswer
	calls   map[string]int
}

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

func (b *tourSecretsBroker) answer(method, path string, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answers[method+" "+path] = tourBrokerAnswer{Status: status, Body: string(encoded)}
}

func (b *tourSecretsBroker) callsTo(method, path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[method+" "+path]
}

type tourMoveRegistrations struct {
	mu   sync.Mutex
	live map[string]listenerwire.LiveMoveRegistration
}

func (moves *tourMoveRegistrations) register(registration listenerwire.LiveMoveRegistration) {
	moves.mu.Lock()
	defer moves.mu.Unlock()
	moves.live[registration.SessionID] = registration
}

func (moves *tourMoveRegistrations) answer(w http.ResponseWriter, session string) {
	moves.mu.Lock()
	registration, live := moves.live[session]
	moves.mu.Unlock()
	if !live {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	WriteJSON(w, http.StatusOK, registration)
}
