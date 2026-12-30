// Package listenerclienttest supplies HTTP fixtures for Envoy clients.
package listenerclienttest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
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
	paged       [][]listenerwire.SessionInfo
	missingLink bool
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

// Pages serves a fixed snapshot through relative next links, or omits them when broken is true.
func (s *Server) Pages(broken bool, pages ...[]listenerwire.SessionInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.missingLink = broken
	s.paged = slices.Clone(pages)
	for i := range s.paged {
		s.paged[i] = slices.Clone(pages[i])
	}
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
	query := r.URL.Query()
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone(), Body: body})
	owner, bound := s.credentials[r.Header.Get("Authorization")]
	sequence := s.scripts[key]
	pages, broken := s.paged, s.missingLink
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
	if key == "GET /v1/sessions" && len(pages) > 0 {
		page(w, query, pages, broken)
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

func page(w http.ResponseWriter, query url.Values, pages [][]listenerwire.SessionInfo, broken bool) {
	index := 0
	if token := query.Get("page_token"); token != "" {
		parsed, err := strconv.Atoi(token)
		if err != nil || parsed < 1 || parsed >= len(pages) {
			http.Error(w, "invalid page token", 400)
			return
		}
		index = parsed
	}
	total := 0
	for _, page := range pages {
		total += len(page)
	}
	w.Header().Set(listenerwire.SessionsTotalHeader, strconv.Itoa(total))
	if !broken && index+1 < len(pages) {
		query.Set("page_token", strconv.Itoa(index+1))
		w.Header().Set("Link", fmt.Sprintf(`</v1/sessions?%s>; rel="next"`, query.Encode()))
	}
	w.Header().Set("Content-Type", "application/json")
	data := pages[index]
	if data == nil {
		data = []listenerwire.SessionInfo{}
	}
	_ = json.NewEncoder(w).Encode(data)
}
