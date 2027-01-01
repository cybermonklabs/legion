//go:build testhooks

package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var hookedWriteMethods = []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete}

type writeConflictInput struct {
	Method      string          `json:"method" required:"true"`
	Path        string          `json:"path" required:"true"`
	SQLState    string          `json:"sqlstate" required:"true"`
	Attempts    json.RawMessage `json:"attempts" required:"true"`
	Place       string          `json:"place" required:"true"`
	Transaction int             `json:"transaction"`
	Statement   string          `json:"statement"`
}

type writeConflictArmed struct {
	ID string `json:"id"`
}

type writeAttemptsAnswer struct {
	Attempts []core.WriteAttemptTrace `json:"attempts"`
}

type roomRecoveryHoldInput struct {
	ArtifactID string `json:"artifact_id" required:"true"`
	DelayMS    int64  `json:"delay_ms"`
}

func (s *server) mountConflictHook(deps core.Deps) {
	if deps.TestHooks.Enabled {
		s.Hooks.ConflictHook = &core.WriteConflictHook{}
	}
}

func (s *server) traceWriteAttempts(r *http.Request) *core.WriteAttemptTraces {
	return s.Hooks.ConflictHook.Request(r, s.Clock().Now)
}

func (s *server) armWriteConflict(w http.ResponseWriter, r *http.Request) {
	var input writeConflictInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !namesHookedWrite(input.Method, input.Path) {
		core.WriteError(w, r, apicode.InvalidBody, "want {method: POST, PATCH, PUT or DELETE, path: a request path}")
		return
	}
	var attempt int
	if string(input.Attempts) != `"every"` && (json.Unmarshal(input.Attempts, &attempt) != nil || attempt < 1 || attempt > core.MaxWriteAttempts) {
		core.WriteError(w, r, apicode.InvalidBody, `attempts must be 1, 2, 3 or "every"`)
		return
	}
	fault := store.ConflictFault{SQLState: input.SQLState, Place: store.ConflictPlace(input.Place), Transaction: input.Transaction, Statement: input.Statement}
	if err := fault.Validate(); err != nil {
		core.WriteError(w, r, apicode.InvalidBody, err.Error())
		return
	}
	armed := core.WriteConflictCase{Id: uuid.NewString(), Route: input.Method + " " + input.Path, Attempt: attempt, Fault: fault}
	hook := s.Hooks.ConflictHook
	hook.Mu.Lock()
	hook.Cases = append(hook.Cases, armed)
	hook.Mu.Unlock()
	routing.WriteJSON(w, http.StatusCreated, writeConflictArmed{ID: armed.Id})
}

func (s *server) disarmWriteConflict(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	hook := s.Hooks.ConflictHook
	hook.Mu.Lock()
	hook.Cases = slices.DeleteFunc(hook.Cases, func(armed core.WriteConflictCase) bool { return armed.Id == id })
	hook.Mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) readWriteAttempts(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	method, path := query.Get("method"), query.Get("path")
	if !namesHookedWrite(method, path) {
		core.WriteError(w, r, apicode.InvalidQuery, "want method=POST, PATCH, PUT or DELETE and path=a request path")
		return
	}
	hook := s.Hooks.ConflictHook
	answer := writeAttemptsAnswer{Attempts: []core.WriteAttemptTrace{}}
	hook.Mu.Lock()
	for _, trace := range hook.Traces {
		if trace.Route == method+" "+path {
			answer.Attempts = append(answer.Attempts, *trace)
		}
	}
	hook.Mu.Unlock()
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) holdRoomRecovery(w http.ResponseWriter, r *http.Request) {
	var input roomRecoveryHoldInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	artifactID, err := uuid.Parse(input.ArtifactID)
	if err != nil || input.DelayMS < 0 || input.DelayMS > contracts.IdempotencyRunLimit.Milliseconds() {
		core.WriteError(w, r, apicode.InvalidBody,
			"want {artifact_id: a document's id, delay_ms: 0 to disarm, at most the keyed handler's limit}")
		return
	}
	hooks, ok := s.Deps.Docs.(documentkit.DocumentTestHooks)
	if !ok {
		documentkit.WriteDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return
	}
	delay := time.Duration(input.DelayMS) * time.Millisecond
	released := s.Hooks.ConflictHook.ArmRoomHold(artifactID.String(), delay > 0)
	var hold func()
	if released != nil {
		hold = func() {
			timer := s.Clock().NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C():
			case <-released:
			}
		}
	}
	if err := hooks.HoldFailedEviction(artifactID.String(), hold); err != nil {
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func namesHookedWrite(method, path string) bool {
	return slices.Contains(hookedWriteMethods, method) && strings.HasPrefix(path, "/")
}
