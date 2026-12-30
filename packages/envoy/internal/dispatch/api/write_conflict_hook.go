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

const writeAttemptTracesKept = 1024

var hookedWriteMethods = []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete}

type writeConflictHook struct {
	mu        sync.Mutex
	cases     []writeConflictCase
	traces    []*writeAttemptTrace
	roomHolds map[string]chan struct{}
}

type writeConflictCase struct {
	id      string
	route   string
	attempt int
	fault   store.ConflictFault
}

type writeConflictInput struct {
	Method      string              `json:"method" required:"true"`
	Path        string              `json:"path" required:"true"`
	SQLState    string              `json:"sqlstate" required:"true"`
	Attempts    json.RawMessage     `json:"attempts" required:"true"`
	Place       store.ConflictPlace `json:"place" required:"true"`
	Transaction int                 `json:"transaction"`
	Statement   string              `json:"statement"`
}

type writeConflictArmed struct {
	ID string `json:"id"`
}

type writeAttemptsAnswer struct {
	Attempts []writeAttemptTrace `json:"attempts"`
}

type writeAttemptTrace struct {
	route               string
	RequestID           string               `json:"request_id"`
	Attempt             int                  `json:"attempt"`
	StartedAt           time.Time            `json:"started_at"`
	EndedAt             time.Time            `json:"ended_at"`
	Status              int                  `json:"status"`
	CaseID              string               `json:"case_id,omitempty"`
	WritingTransactions int                  `json:"writing_transactions"`
	Refusals            []store.Refusal      `json:"refusals"`
	Durable             []string             `json:"durable"`
	Rooms               []store.RoomRecovery `json:"rooms"`
}

type roomRecoveryHoldInput struct {
	ArtifactID string `json:"artifact_id" required:"true"`
	DelayMS    int64  `json:"delay_ms"`
}

func (s *server) armWriteConflict(w http.ResponseWriter, r *http.Request) {
	var input writeConflictInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !namesHookedWrite(input.Method, input.Path) {
		writeError(w, r, apicode.InvalidBody, "want {method: POST, PATCH, PUT or DELETE, path: a request path}")
		return
	}
	var attempt int
	if string(input.Attempts) != `"every"` && (json.Unmarshal(input.Attempts, &attempt) != nil || attempt < 1 || attempt > maxWriteAttempts) {
		writeError(w, r, apicode.InvalidBody, `attempts must be 1, 2, 3 or "every"`)
		return
	}
	fault := store.ConflictFault{SQLState: input.SQLState, Place: input.Place, Transaction: input.Transaction, Statement: input.Statement}
	if err := fault.Validate(); err != nil {
		writeError(w, r, apicode.InvalidBody, err.Error())
		return
	}
	armed := writeConflictCase{id: uuid.NewString(), route: input.Method + " " + input.Path, attempt: attempt, fault: fault}
	hook := s.conflictHook
	hook.mu.Lock()
	hook.cases = append(hook.cases, armed)
	hook.mu.Unlock()
	WriteJSON(w, http.StatusCreated, writeConflictArmed{ID: armed.id})
}

func (s *server) disarmWriteConflict(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	hook := s.conflictHook
	hook.mu.Lock()
	hook.cases = slices.DeleteFunc(hook.cases, func(armed writeConflictCase) bool { return armed.id == id })
	hook.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) readWriteAttempts(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	method, path := query.Get("method"), query.Get("path")
	if !namesHookedWrite(method, path) {
		writeError(w, r, apicode.InvalidQuery, "want method=POST, PATCH, PUT or DELETE and path=a request path")
		return
	}
	hook := s.conflictHook
	answer := writeAttemptsAnswer{Attempts: []writeAttemptTrace{}}
	hook.mu.Lock()
	for _, trace := range hook.traces {
		if trace.route == method+" "+path {
			answer.Attempts = append(answer.Attempts, *trace)
		}
	}
	hook.mu.Unlock()
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) holdRoomRecovery(w http.ResponseWriter, r *http.Request) {
	var input roomRecoveryHoldInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	artifactID, err := uuid.Parse(input.ArtifactID)
	if err != nil || input.DelayMS < 0 || input.DelayMS > contracts.IdempotencyRunLimit.Milliseconds() {
		writeError(w, r, apicode.InvalidBody,
			"want {artifact_id: a document's id, delay_ms: 0 to disarm, at most the keyed handler's limit}")
		return
	}
	hooks, ok := s.deps.Docs.(documentTestHooks)
	if !ok {
		writeDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return
	}
	delay := time.Duration(input.DelayMS) * time.Millisecond
	released := s.conflictHook.armRoomHold(artifactID.String(), delay > 0)
	var hold func()
	if released != nil {
		hold = func() {
			timer := s.clock().NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C():
			case <-released:
			}
		}
	}
	if err := hooks.HoldFailedEviction(artifactID.String(), hold); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *writeConflictHook) armRoomHold(artifactID string, arm bool) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if earlier, held := h.roomHolds[artifactID]; held {
		close(earlier)
		delete(h.roomHolds, artifactID)
	}
	if !arm {
		return nil
	}
	if h.roomHolds == nil {
		h.roomHolds = make(map[string]chan struct{})
	}
	released := make(chan struct{})
	h.roomHolds[artifactID] = released
	return released
}

func namesHookedWrite(method, path string) bool {
	return slices.Contains(hookedWriteMethods, method) && strings.HasPrefix(path, "/")
}

type writeAttemptTraces struct {
	hook      *writeConflictHook
	now       func() time.Time
	route     string
	requestID string
	current   *writeAttemptTrace
}

func (h *writeConflictHook) request(r *http.Request, now func() time.Time) *writeAttemptTraces {
	if h == nil {
		return nil
	}
	return &writeAttemptTraces{hook: h, now: now, route: r.Method + " " + r.URL.Path, requestID: uuid.NewString()}
}

func (t *writeAttemptTraces) start(number int, attempt *store.Attempt) {
	if t == nil {
		return
	}
	t.current = &writeAttemptTrace{route: t.route, RequestID: t.requestID, Attempt: number, StartedAt: t.now()}
	t.hook.mu.Lock()
	defer t.hook.mu.Unlock()
	for _, armed := range slices.Backward(t.hook.cases) {
		if armed.route == t.route && (armed.attempt == 0 || armed.attempt == number) && attempt.ArmConflict(armed.fault) == nil {
			t.current.CaseID = armed.id
			return
		}
	}
}

func (t *writeAttemptTraces) end(status int, attempt *store.Attempt) {
	if t == nil {
		return
	}
	trace := t.current
	trace.EndedAt, trace.Status = t.now(), status
	if !attempt.ConflictFired() {
		trace.CaseID = ""
	}
	trace.WritingTransactions = attempt.WritingTransactions()
	trace.Refusals = append([]store.Refusal{}, attempt.Refusals()...)
	trace.Durable = append([]string{}, attempt.Durable()...)
	trace.Rooms = attempt.Rooms()
	t.hook.mu.Lock()
	defer t.hook.mu.Unlock()
	t.hook.traces = append(t.hook.traces, trace)
	if excess := len(t.hook.traces) - writeAttemptTracesKept; excess > 0 {
		t.hook.traces = slices.Delete(t.hook.traces, 0, excess)
	}
}

func (t *writeAttemptTraces) recovered(attempt *store.Attempt) {
	if t == nil {
		return
	}
	rooms := attempt.Rooms()
	t.hook.mu.Lock()
	defer t.hook.mu.Unlock()
	t.current.Rooms = rooms
}
