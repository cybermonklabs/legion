package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// writeConflictHook is process-local and exists only when the private hooks are mounted.
type writeConflictHook struct {
	mu       sync.Mutex
	cases    []writeConflictCase
	attempts map[string][]writeAttemptTrace
}

type writeConflictInput struct {
	Method      string              `json:"method"`
	Path        string              `json:"path"`
	SQLState    string              `json:"sqlstate"`
	Attempts    json.RawMessage     `json:"attempts"`
	Transaction int                 `json:"transaction"`
	Place       store.ConflictPlace `json:"place"`
	Statement   string              `json:"statement"`
}

type writeConflictCase struct {
	id      string
	route   string
	attempt int // Zero means every attempt.
	fault   store.ConflictFault
}

type writeAttemptTrace struct {
	RequestID           string               `json:"request_id"`
	Attempt             int                  `json:"attempt"`
	StartedAt           time.Time            `json:"started_at"`
	EndedAt             time.Time            `json:"ended_at"`
	Status              int                  `json:"status"`
	SQLState            string               `json:"sqlstate,omitempty"`
	Place               store.RefusalPlace   `json:"place,omitempty"`
	CaseID              string               `json:"case_id,omitempty"`
	WritingTransactions int                  `json:"writing_transactions"`
	Launches            []string             `json:"launches"`
	Rooms               []store.RoomRecovery `json:"rooms"`
	Refusals            []store.Refusal      `json:"refusals,omitempty"`
	DurableReasons      []string             `json:"durable_reasons,omitempty"`
}

func (s *server) mountWriteConflictHooks(mux RouteMux) {
	s.conflictHook = &writeConflictHook{attempts: make(map[string][]writeAttemptTrace)}
	mount := func(pattern string, h http.HandlerFunc) {
		mux.HandleFunc(pattern, s.decideBrokerToken(routeContext(func(w http.ResponseWriter, r *http.Request) {
			if s.requireAuthenticated(w, r) {
				h(w, r)
			}
		})))
	}
	mount("POST /_test/write-conflicts", s.armWriteConflict)
	mount("DELETE /_test/write-conflicts/{id}", s.clearWriteConflict)
	mount("GET /_test/write-attempts", s.readWriteAttempts)
	mount("POST /_test/room-recovery-holds", s.holdRoomRecovery)
}

func (s *server) armWriteConflict(w http.ResponseWriter, r *http.Request) {
	var input writeConflictInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !writeMethod(input.Method) || !strings.HasPrefix(input.Path, "/") {
		writeError(w, r, apicode.InvalidBody, "method must be POST, PATCH, PUT or DELETE, and path must be an exact request path")
		return
	}
	var number int
	if string(input.Attempts) != `"every"` && (json.Unmarshal(input.Attempts, &number) != nil || number < 1 || number > maxWriteAttempts) {
		writeError(w, r, apicode.InvalidBody, `attempts must be 1, 2, 3 or "every"`)
		return
	}
	fault := store.ConflictFault{SQLState: input.SQLState, Transaction: input.Transaction, Place: input.Place, Statement: input.Statement}
	if err := fault.Validate(); err != nil {
		writeError(w, r, apicode.InvalidBody, err.Error())
		return
	}
	c := writeConflictCase{id: uuid.NewString(), route: input.Method + " " + input.Path, attempt: number, fault: fault}
	h := s.conflictHook
	h.mu.Lock()
	h.cases = append(h.cases, c)
	h.mu.Unlock()
	WriteJSON(w, http.StatusCreated, struct {
		ID string `json:"id"`
	}{ID: c.id})
}

func (s *server) clearWriteConflict(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	h := s.conflictHook
	h.mu.Lock()
	h.cases = slices.DeleteFunc(h.cases, func(c writeConflictCase) bool { return c.id == id })
	h.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) readWriteAttempts(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	method, path := query.Get("method"), query.Get("path")
	if !writeMethod(method) || !strings.HasPrefix(path, "/") {
		writeError(w, r, apicode.InvalidQuery, "method and exact path are required")
		return
	}
	h := s.conflictHook
	h.mu.Lock()
	attempts := append([]writeAttemptTrace{}, h.attempts[method+" "+path]...)
	h.mu.Unlock()
	slices.SortStableFunc(attempts, func(a, b writeAttemptTrace) int { return a.StartedAt.Compare(b.StartedAt) })
	WriteJSON(w, http.StatusOK, struct {
		Attempts []writeAttemptTrace `json:"attempts"`
	}{Attempts: attempts})
}

func (s *server) holdRoomRecovery(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ArtifactID string `json:"artifact_id"`
		DelayMS    int64  `json:"delay_ms"`
	}
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	artifactID, err := uuid.Parse(input.ArtifactID)
	if err != nil || input.DelayMS < 0 || input.DelayMS > contracts.IdempotencyRunLimit.Milliseconds() {
		writeError(w, r, apicode.InvalidBody, "artifact_id must be a UUID and delay_ms must be between zero and the keyed handler's limit")
		return
	}
	hooks, ok := s.deps.Docs.(documentTestHooks)
	if !ok {
		writeDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return
	}
	var hold func()
	if delay := time.Duration(input.DelayMS) * time.Millisecond; delay > 0 {
		hold = func() { time.Sleep(delay) }
	}
	if err := hooks.HoldFailedEviction(artifactID.String(), hold); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *writeConflictHook) start(r *http.Request, id string, number int, started time.Time, attempt *store.Attempt) writeAttemptTrace {
	trace := writeAttemptTrace{RequestID: id, Attempt: number, StartedAt: started}
	key := r.Method + " " + r.URL.Path
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range slices.Backward(h.cases) {
		if c.route == key && (c.attempt == 0 || c.attempt == number) {
			// armWriteConflict validated this fault before storing it.
			_ = attempt.SetConflictFault(c.fault)
			trace.CaseID = c.id
			break
		}
	}
	return trace
}

// record publishes a finished handler before any waits. Its returned function adds the recovery
// times once the runner has waited, so a test can see the failure while it holds the eviction.
func (h *writeConflictHook) record(r *http.Request, trace writeAttemptTrace, status int, attempt *store.Attempt) func() {
	trace.Status = status
	trace.Refusals = attempt.Refusals()
	if n := len(trace.Refusals); n > 0 {
		trace.SQLState, trace.Place = trace.Refusals[n-1].SQLState, trace.Refusals[n-1].Place
	}
	if !attempt.ConflictFaultFired() || trace.SQLState == "" {
		trace.CaseID = ""
	}
	trace.WritingTransactions = attempt.WritingTransactions()
	_, trace.DurableReasons = attempt.Durable()
	trace.Launches = attempt.Launches()
	if trace.Launches == nil {
		trace.Launches = []string{}
	}
	trace.Rooms = attempt.RoomRecoveries()
	if trace.Rooms == nil {
		trace.Rooms = []store.RoomRecovery{}
	}
	key := r.Method + " " + r.URL.Path
	h.mu.Lock()
	index := len(h.attempts[key])
	h.attempts[key] = append(h.attempts[key], trace)
	h.mu.Unlock()
	if len(trace.Rooms) == 0 {
		return nil
	}
	return func() {
		rooms := attempt.RoomRecoveries()
		h.mu.Lock()
		h.attempts[key][index].Rooms = rooms
		h.mu.Unlock()
	}
}
