//go:build testhooks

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

type writeConflictArmed struct {
	ID string `json:"id"`
}

type writeAttemptsAnswer struct {
	Attempts []writeAttemptTrace `json:"attempts"`
}

type roomRecoveryHoldInput struct {
	ArtifactID string `json:"artifact_id"`
	DelayMS    int64  `json:"delay_ms"`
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

func (s *server) armWriteConflict(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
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
	h := s.hooks.conflictHook
	h.mu.Lock()
	h.cases = append(h.cases, c)
	h.mu.Unlock()
	WriteJSON(w, http.StatusCreated, writeConflictArmed{ID: c.id})
}

func (s *server) clearWriteConflict(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	h := s.hooks.conflictHook
	h.mu.Lock()
	h.cases = slices.DeleteFunc(h.cases, func(c writeConflictCase) bool { return c.id == id })
	h.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) readWriteAttempts(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := r.URL.Query()
	method, path := query.Get("method"), query.Get("path")
	if !writeMethod(method) || !strings.HasPrefix(path, "/") {
		writeError(w, r, apicode.InvalidQuery, "method and exact path are required")
		return
	}
	h := s.hooks.conflictHook
	h.mu.Lock()
	attempts := append([]writeAttemptTrace{}, h.attempts[method+" "+path]...)
	h.mu.Unlock()
	slices.SortStableFunc(attempts, func(a, b writeAttemptTrace) int { return a.StartedAt.Compare(b.StartedAt) })
	WriteJSON(w, http.StatusOK, writeAttemptsAnswer{Attempts: attempts})
}

func (s *server) holdRoomRecovery(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input roomRecoveryHoldInput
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

// armConflictFaults gives a server with Deps.TestHooks.Enabled its write-conflict hook
// (serverHooks.conflictHook), which register arms once the routes are mounted. A server without
// the hooks has none, so its writes are never traced or faulted.
func (s *server) armConflictFaults() {
	if s.deps.TestHooks.Enabled {
		s.hooks.conflictHook = &writeConflictHook{attempts: make(map[string][]writeAttemptTrace)}
	}
}

// writeAttemptRequestID is the id writeAttempts gives one write request's attempts in their
// traces: a new one on a server with the write-conflict hook, and none on a server without.
func (s *server) writeAttemptRequestID() string {
	if s.hooks.conflictHook == nil {
		return ""
	}
	return uuid.NewString()
}

// writeAttemptTraced is one attempt's trace, begun before its handler runs (traceWriteAttempt) and
// recorded once it has answered (recordWriteAttempt). Its zero value, on a server without the
// write-conflict hook, traces nothing.
type writeAttemptTraced struct {
	hook  *writeConflictHook
	trace writeAttemptTrace
}

// traceWriteAttempt begins the trace of attempt number of a write request, arming the fault a
// case of the hook holds for that attempt.
func (s *server) traceWriteAttempt(r *http.Request, requestID string, number int, attempt *store.Attempt) writeAttemptTraced {
	h := s.hooks.conflictHook
	if h == nil {
		return writeAttemptTraced{}
	}
	return writeAttemptTraced{hook: h, trace: h.start(r, requestID, number, s.clock().Now(), attempt)}
}

// recordWriteAttempt records the attempt's trace with the status it answered, and answers what
// adds the attempt's room recoveries once the runner has waited for them (writeConflictHook.record),
// nil where there is nothing to add.
func (s *server) recordWriteAttempt(r *http.Request, traced writeAttemptTraced, status int, attempt *store.Attempt) func() {
	if traced.hook == nil {
		return nil
	}
	traced.trace.EndedAt = s.clock().Now()
	return traced.hook.record(r, traced.trace, status, attempt)
}

// beforeWriteAttempt is TestHooks.BeforeWriteAttempt's answer for attempt number of r, nil on a
// server without the hooks or without that function.
func (s *server) beforeWriteAttempt(r *http.Request, number int) error {
	before := s.deps.TestHooks.BeforeWriteAttempt
	if !s.deps.TestHooks.Enabled || before == nil {
		return nil
	}
	return before(r, number)
}

// testWriteAttemptWait is the wait a test set before a write's next attempt
// (serverHooks.writeAttemptDelay), and whether one is set.
func (s *server) testWriteAttemptWait() (time.Duration, bool) {
	if s.hooks.writeAttemptDelay == nil {
		return 0, false
	}
	return s.hooks.writeAttemptDelay(), true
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
