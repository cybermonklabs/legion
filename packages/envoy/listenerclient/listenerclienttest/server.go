// Package listenerclienttest supplies HTTP fixtures for Envoy clients.
package listenerclienttest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Answer is one scripted HTTP response. Drop closes the connection after reading the request.
// EchoCredentials answers Status with an APIError whose error text holds the request's
// Authorization and DPoP headers, as a careless server might.
type Answer struct {
	Status          int
	Header          http.Header
	Body            string
	Drop            bool
	EchoCredentials bool
}

// Request records what the listener received.
type Request struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	Body   []byte
}

// Server records requests and serves scripts for each method and path.
type Server struct {
	server      *httptest.Server
	mu          sync.Mutex
	scripts     map[string][]Answer
	credentials map[string]string
	requests    []Request
}

// New starts a temporary listener.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{scripts: make(map[string][]Answer), credentials: make(map[string]string)}
	s.server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.server.Close)
	return s
}

// URL is the temporary listener's base URL.
func (s *Server) URL() string { return s.server.URL }

// Credential enforces the owner of source_session for this Authorization header.
func (s *Server) Credential(authorization, owner string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.credentials[authorization] = owner
}

// Script installs a response sequence. Its last answer repeats.
func (s *Server) Script(method, path string, answers ...Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scripts[method+" "+path] = slices.Clone(answers)
}

// Requests returns a copy of the requests received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.requests)
	for i, r := range out {
		out[i].Header = r.Header.Clone()
		out[i].Body = slices.Clone(r.Body)
		out[i].Query = make(url.Values, len(r.Query))
		for key, values := range r.Query {
			out[i].Query[key] = slices.Clone(values)
		}
	}
	return out
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read request", 400)
		return
	}
	key := r.Method + " " + r.URL.Path
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone(), Body: body})
	owner, bound := s.credentials[r.Header.Get("Authorization")]
	sequence := s.scripts[key]
	if len(sequence) > 1 {
		s.scripts[key] = sequence[1:]
	}
	s.mu.Unlock()
	if bound && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/publish") {
		var message listenerwire.MessageBody
		if json.Unmarshal(body, &message) != nil {
			http.Error(w, "read message", 400)
			return
		}
		source := message.SourceSession
		if parent, ok := contracts.TaskSubagentOwner(source); ok {
			source = parent
		}
		if source != "" && source != owner {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"the credential does not prove the source session","expected":["source_session"]}`)
			return
		}
	}
	if len(sequence) > 0 {
		answer := sequence[0]
		if answer.EchoCredentials {
			echoed, _ := json.Marshal(listenerwire.APIError{Error: "refused " + r.Header.Get("Authorization") + " with proof " + r.Header.Get("DPoP"), Expected: []string{r.Header.Get("Authorization")}})
			answer.Body = string(echoed)
		}
		reply(w, answer)
		return
	}
	http.NotFound(w, r)
}

func reply(w http.ResponseWriter, answer Answer) {
	if answer.Drop {
		c, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = c.Close()
		}
		return
	}
	for k, v := range answer.Header {
		w.Header()[k] = slices.Clone(v)
	}
	w.Header().Set("Content-Type", "application/json")
	if answer.Status != 0 {
		w.WriteHeader(answer.Status)
	}
	_, _ = io.WriteString(w, answer.Body)
}
