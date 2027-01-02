// Package listenerclienttest supplies HTTP fixtures for Envoy clients.
package listenerclienttest

import (
	"encoding/json"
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

// Answer is one scripted HTTP response. Drop closes the connection after reading the request (on
// HTTP/2, it resets the request's stream). Hold reads the request and never answers: the handler
// returns when the client closes the connection. Stall sends Status, the headers and the first half
// of Body, and then sends nothing more until the client closes the connection. Cut sends Status, the
// headers with the Content-Length of the whole Body and the first half of Body, and then breaks the
// connection (on HTTP/2, the stream), so the answer's body is cut short. Reached, when not nil, gets
// a value, without waiting for a reader, once the request was read and the handler drops, holds,
// stalls or cuts.
// EchoCredentials answers Status with an APIError whose error text holds the request's
// Authorization and DPoP headers, as a careless server might. Receipt answers a send (POST
// /v1/messages/send) as the listener does: the stored message's receipt, whose event_id is the
// stored message's, whose dedupe_key names the request's idempotency key
// (contracts.AgentSendDedupeKey) and whose duplicate is true when an earlier request stored the
// same key.
type Answer struct {
	Status          int
	Header          http.Header
	Body            string
	Drop            bool
	EchoCredentials bool
	Receipt         bool
	Hold            bool
	Stall           bool
	Cut             bool
	Reached         chan<- struct{}
}

// Request records what the listener received. Proto is the request's HTTP major version (2 for
// HTTP/2).
type Request struct {
	Proto  int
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
	effects     []Request
	stored      map[string]string
}

// New starts a temporary listener.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{scripts: make(map[string][]Answer), credentials: make(map[string]string), stored: make(map[string]string)}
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
	return cloneRequests(s.requests)
}

// Effects returns the messages the listener stored on path, as the listener keeps one message for
// each idempotency key: each send or publish it read and answered with a status below 400, or
// dropped after reading, whose key no earlier stored message on path holds.
func (s *Server) Effects(path string) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Request
	for _, r := range s.effects {
		if r.Path == path {
			out = append(out, r)
		}
	}
	return cloneRequests(out)
}

func cloneRequests(requests []Request) []Request {
	out := slices.Clone(requests)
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

func isMessage(path string) bool {
	return path == "/v1/messages/send" || path == "/v1/messages/publish"
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read request", 400)
		return
	}
	key := r.Method + " " + r.URL.Path
	request := Request{Proto: r.ProtoMajor, Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone(), Body: body}
	var message listenerwire.SendRequest
	readable := json.Unmarshal(body, &message) == nil
	s.mu.Lock()
	s.requests = append(s.requests, request)
	owner, bound := s.credentials[r.Header.Get("Authorization")]
	sequence := s.scripts[key]
	if len(sequence) > 1 {
		s.scripts[key] = sequence[1:]
	}
	s.mu.Unlock()
	if bound && isMessage(r.URL.Path) {
		if !readable {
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
	if len(sequence) == 0 {
		http.NotFound(w, r)
		return
	}
	answer := sequence[0]
	eventID, duplicate := "", false
	if isMessage(r.URL.Path) && (answer.Drop || answer.Status < 400) {
		eventID, duplicate = s.store(request, message.IdempotencyKey)
	}
	if answer.EchoCredentials {
		echoed, _ := json.Marshal(listenerwire.APIError{Error: "refused " + r.Header.Get("Authorization") + " with proof " + r.Header.Get("DPoP"), Expected: []string{r.Header.Get("Authorization")}})
		answer.Body = string(echoed)
	}
	if answer.Receipt {
		receipt, _ := json.Marshal(listenerwire.SendResponse{
			Envelope:  listenerwire.Envelope{EventID: eventID, Source: "agent", Topic: contracts.LegacyAgentSubject(message.TargetSession), DedupeKey: contracts.AgentSendDedupeKey(message.TargetSession, message.IdempotencyKey)},
			Recipient: message.TargetSession, State: "connected", Duplicate: duplicate,
		})
		answer.Body = string(receipt)
	}
	switch {
	case answer.Hold:
		reached(answer)
		<-r.Context().Done()
	case answer.Stall:
		answer.Body = answer.Body[:len(answer.Body)/2]
		reply(w, answer)
		_ = http.NewResponseController(w).Flush()
		reached(answer)
		<-r.Context().Done()
	case answer.Cut:
		w.Header().Set("Content-Length", strconv.Itoa(len(answer.Body)))
		answer.Body = answer.Body[:len(answer.Body)/2]
		reply(w, answer)
		_ = http.NewResponseController(w).Flush()
		reached(answer)
		panic(http.ErrAbortHandler)
	case answer.Drop:
		reached(answer)
		reply(w, answer)
	default:
		reply(w, answer)
	}
}

func reached(answer Answer) {
	if answer.Reached != nil {
		select {
		case answer.Reached <- struct{}{}:
		default:
		}
	}
}

func (s *Server) store(request Request, key string) (eventID string, duplicate bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := request.Path + " " + key
	if eventID, duplicate = s.stored[held]; duplicate && key != "" {
		return eventID, true
	}
	s.effects = append(s.effects, request)
	eventID = "e-" + strconv.Itoa(len(s.effects))
	if key != "" {
		s.stored[held] = eventID
	}
	return eventID, false
}

func reply(w http.ResponseWriter, answer Answer) {
	if answer.Drop {
		c, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		_ = c.Close()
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
