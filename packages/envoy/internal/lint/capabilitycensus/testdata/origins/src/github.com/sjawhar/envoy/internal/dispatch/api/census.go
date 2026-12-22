// Package api stands in for the server's package api in the census's origins tree: the forms the
// census reads a refusal by, and, in origins.go, the origins the census reads through a conversion
// to error, a call whose arguments are another call's results, errors.As's target, a function
// literal's assignment, and a field written only by known values.
package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/keeper"
)

type server struct {
	limits []bodyLimit
	mixed  mixedPlan
}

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
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		writeError(w, r, apiErr.code, apiErr.message)
		return
	}
	var conflict *conflictError
	if errors.As(err, &conflict) {
		writeError(w, r, apicode.ParentConflict, conflict.Error())
		return
	}
	var bad *keeper.BadPointerError
	if errors.As(err, &bad) {
		writeError(w, r, apicode.InvalidPointer, bad.Error())
		return
	}
	if errors.Is(err, keeper.ErrGone) {
		writeError(w, r, apicode.NotFound, "gone")
		return
	}
	writeError(w, r, apicode.InternalError, "internal server error")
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
	declareCapabilityJudge("POST /api/v2/origins/conversion", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/spread", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/spread-summary", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/as-local", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/literal", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/literal-summary", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/too-large", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/conflict", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/reply", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/open-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/closed-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/shared-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/sealed-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/named-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/param-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/call-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/held-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/free-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/mixed-field", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/literal-local", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/folded", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/transacted", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/gated", (*server).judgeNothing)
	declareCapabilityJudge("POST /api/v2/origins/hooked", (*server).judgeNothing)
}

// judgeNothing is every route's judge: it reaches no rule, so the census reports each rule a
// route's handler reaches.
func (s *server) judgeNothing(input string) error { return nil }

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return route.Handler
}

func (s *server) judgeStep(input string) error { return nil }
