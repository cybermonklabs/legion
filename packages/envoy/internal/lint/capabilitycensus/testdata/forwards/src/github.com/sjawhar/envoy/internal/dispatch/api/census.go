// Package api stands in for the server's package api in the forwards module of the census's
// tests: an error a route's handler hands a helper that hands it to writeHandlerError, through the
// helper's parameter, where the helper tests and leaves pgx.ErrNoRows, or where a route stop of
// one route returns it on the way (rows.go); errors the writer maps only through the helpers it
// decides through, and errors that come back through func parameters of another package
// (decides.go); reads whose error variable is assigned twice, one-row stops, and a read one entry of
// another package returns and another logs (onerow.go).
package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/indexer"
)

type server struct{ hooks hookList }

type apiRoute struct{ Handler http.HandlerFunc }

type apiError struct {
	code    apicode.Code
	message string
}

func (e *apiError) Error() string { return e.message }

func errorf(code apicode.Code, format string, args ...any) *apiError {
	return &apiError{code: code, message: fmt.Sprintf(format, args...)}
}

func refusalPair(r *http.Request, code apicode.Code) (string, int) { return r.Method, code.Status() }

func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
}

func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	name, status := refusalPair(r, code)
	WriteJSON(w, status, name+message)
}

func writeErrorAt(w http.ResponseWriter, r *http.Request, code apicode.Code, status int, message string) {
	writeError(w, r, code, message)
}

func writeVersionedError(w http.ResponseWriter, version string, code apicode.Code, status int, message string) {
	WriteJSON(w, status, message)
}

func refuseMissingScope(w http.ResponseWriter, r *http.Request, scope string) {
	writeError(w, r, apicode.OAuthScopeRequired, "this request needs the "+scope+" scope")
}

func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	err = s.retiredRefusal(err)
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		writeError(w, r, apiErr.code, apiErr.message)
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NotFound, "no such row")
		return
	}
	var stepErr *indexer.StepError
	if errors.As(err, &stepErr) {
		writeError(w, r, apicode.StepRefused, stepErr.Step)
		return
	}
	documentCode, documentError := documentErrorCode(err)
	if documentError && documentCode == apicode.DocSchema {
		writeError(w, r, apicode.DocSchema, err.Error())
		return
	}
	writeError(w, r, apicode.InternalError, err.Error())
}

var handlerErrorWriters = map[string]bool{}

func init() {
	for _, writer := range []any{(*server).writeHandlerError} {
		handlerErrorWriters[fmt.Sprintf("%p", writer)] = true
	}
}

func viewerReads(project string) bool { return access.CredentialCovers(project) }

type ruleAtCall struct {
	code apicode.Code
	rule any
}

func ruleAtCallOf(code apicode.Code, detail string, rule any) *ruleAtCall {
	return &ruleAtCall{code: code, rule: rule}
}

func declareCapabilityJudge(route string, judge any) {}

func init() {
	declareCapabilityJudge("POST /api/v2/forwards/tested", (*server).judgeTested)
	declareCapabilityJudge("POST /api/v2/forwards/answered", (*server).judgeAnswered)
	declareCapabilityJudge("POST /api/v2/forwards/cut", (*server).judgeCut)
	declareCapabilityJudge("POST /api/v2/forwards/uncut", (*server).judgeUncut)
	declareCapabilityJudge("POST /api/v2/forwards/retired", (*server).judgeRetired)
	declareCapabilityJudge("POST /api/v2/forwards/schema", (*server).judgeSchema)
	declareCapabilityJudge("POST /api/v2/forwards/run", (*server).judgeRun)
	declareCapabilityJudge("POST /api/v2/forwards/validate", (*server).judgeValidate)
	declareCapabilityJudge("POST /api/v2/forwards/claim", (*server).judgeClaim)
	declareCapabilityJudge("POST /api/v2/forwards/reclaim", (*server).judgeReclaim)
	declareCapabilityJudge("POST /api/v2/forwards/pinned", (*server).judgePinned)
	declareCapabilityJudge("POST /api/v2/forwards/stale", (*server).judgeStale)
	declareCapabilityJudge("POST /api/v2/forwards/indexed", (*server).judgeIndexed)
	declareCapabilityJudge("POST /api/v2/forwards/titled", (*server).judgeTitled)
	declareCapabilityJudge("POST /api/v2/forwards/handed", (*server).judgeHanded)
	declareCapabilityJudge("POST /api/v2/forwards/keyed", (*server).judgeKeyed)
	declareCapabilityJudge("POST /api/v2/forwards/keyed-twice", (*server).judgeKeyedTwice)
	declareCapabilityJudge("POST /api/v2/forwards/built", (*server).judgeBuilt)
	declareCapabilityJudge("POST /api/v2/forwards/limited", (*server).judgeLimited)
	declareCapabilityJudge("POST /api/v2/forwards/reread", (*server).judgeReread)
	declareCapabilityJudge("POST /api/v2/forwards/reread-unjudged", (*server).judgeRereadUnjudged)
	declareCapabilityJudge("POST /api/v2/forwards/reread-dropped", (*server).judgeRereadDropped)
	declareCapabilityJudge("POST /api/v2/forwards/reread-update", (*server).judgeRereadUpdate)
	declareCapabilityJudge("POST /api/v2/forwards/updated", (*server).judgeUpdated)
	declareCapabilityJudge("POST /api/v2/forwards/built-row", (*server).judgeBuiltRow)
	declareCapabilityJudge("POST /api/v2/forwards/built-other", (*server).judgeBuiltOther)
	declareCapabilityJudge("POST /api/v2/forwards/upsert", (*server).judgeUpsert)
	declareCapabilityJudge("POST /api/v2/forwards/upsert-stale", (*server).judgeUpsertStale)
	declareCapabilityJudge("POST /api/v2/forwards/step-read", (*server).judgeStepRead)
	declareCapabilityJudge("POST /api/v2/forwards/step-other", (*server).judgeStepOther)
	declareCapabilityJudge("POST /api/v2/forwards/encoded", (*server).judgeEncoded)
	declareCapabilityJudge("POST /api/v2/forwards/decoded", (*server).judgeDecoded)
	declareCapabilityJudge("POST /api/v2/forwards/handed-title", (*server).judgeHandedTitle)
	declareCapabilityJudge("POST /api/v2/forwards/spread-row", (*server).judgeSpreadRow)
	declareCapabilityJudge("POST /api/v2/forwards/spread-noted", (*server).judgeSpreadNoted)
	declareCapabilityJudge("POST /api/v2/forwards/wrapped-row", (*server).judgeWrappedRow)
	declareCapabilityJudge("POST /api/v2/forwards/wrapped-noted", (*server).judgeWrappedNoted)
	declareCapabilityJudge("POST /api/v2/forwards/method-row", (*server).judgeMethodRow)
	declareCapabilityJudge("POST /api/v2/forwards/two-paths", (*server).judgeTwoPaths)
	declareCapabilityJudge("POST /api/v2/forwards/two-paths-pinned", (*server).judgeTwoPathsPinned)
	declareCapabilityJudge("POST /api/v2/forwards/titler", (*server).judgeTitler)
	declareCapabilityJudge("POST /api/v2/forwards/flusher", (*server).judgeFlusher)
	declareCapabilityJudge("POST /api/v2/forwards/returned-step", (*server).judgeReturnedStep)
	declareCapabilityJudge("POST /api/v2/forwards/receiver-step", (*server).judgeReceiverStep)
	declareCapabilityJudge("POST /api/v2/forwards/captured-step", (*server).judgeCapturedStep)
	declareCapabilityJudge("POST /api/v2/forwards/captured-here", (*server).judgeCapturedHere)
	declareCapabilityJudge("POST /api/v2/forwards/stored-step", (*server).judgeStoredStep)
	declareCapabilityJudge("POST /api/v2/forwards/queued-step", (*server).judgeQueuedStep)
	declareCapabilityJudge("POST /api/v2/forwards/open-step", (*server).judgeOpenStep)
	declareCapabilityJudge("POST /api/v2/forwards/kind-step", (*server).judgeKindStep)
	declareCapabilityJudge("POST /api/v2/forwards/stepper", (*server).judgeStepper)
	declareCapabilityJudge("POST /api/v2/forwards/captured-own", (*server).judgeCapturedOwn)
	declareCapabilityJudge("POST /api/v2/forwards/captured-other", (*server).judgeCapturedOther)
	declareCapabilityJudge("POST /api/v2/forwards/captured-local", (*server).judgeCapturedLocal)
	declareCapabilityJudge("POST /api/v2/forwards/later-own", (*server).judgeLaterOwn)
	declareCapabilityJudge("POST /api/v2/forwards/later-other", (*server).judgeLaterOther)
	declareCapabilityJudge("POST /api/v2/forwards/later-startup", (*server).judgeLaterStartup)
	declareCapabilityJudge("POST /api/v2/forwards/closers-own", (*server).judgeClosersOwn)
	declareCapabilityJudge("POST /api/v2/forwards/closers-other", (*server).judgeClosersOther)
	declareCapabilityJudge("POST /api/v2/forwards/stopped-literal", (*server).judgeStoppedLiteral)
	declareCapabilityJudge("POST /api/v2/forwards/generic-read", (*server).judgeGenericRead)
	declareCapabilityJudge("POST /api/v2/forwards/generic-collect", (*server).judgeGenericCollect)
	declareCapabilityJudge("POST /api/v2/forwards/table-step", (*server).judgeTableStep)
	declareCapabilityJudge("POST /api/v2/forwards/switched-read", (*server).judgeSwitchedRead)
	declareCapabilityJudge("POST /api/v2/forwards/deploy-read", (*server).judgeDeployRead)
	declareCapabilityJudge("POST /api/v2/forwards/child-parent", (*server).judgeChildParent)
	declareCapabilityJudge("POST /api/v2/forwards/cancel", (*server).judgeCancel)
	declareCapabilityJudge("POST /api/v2/forwards/hooks-add", (*server).judgeHooksAdd)
	declareCapabilityJudge("POST /api/v2/forwards/hooks-run", (*server).judgeHooksRun)
	declareCapabilityJudge("POST /api/v2/forwards/later-both", (*server).judgeLaterBoth)
	declareCapabilityJudge("POST /api/v2/forwards/steps-other", (*server).judgeStepsOther)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return route.Handler
}

func (s *server) judgeStep(input string) error { return stepRead(context.Background(), input) }
