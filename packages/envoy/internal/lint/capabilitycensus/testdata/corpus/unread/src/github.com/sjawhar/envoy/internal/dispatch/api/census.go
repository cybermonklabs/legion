// Package api stands in for the server's package api in the unread tree of the census's
// corpus: the forms the census reads a refusal by, routeLayers and judgeStep, and the routes whose
// handlers and judges the tree's rows (rows*.go) plant their forms in. Each function a row names
// carries a "// corpus: <kind>/<form>" line; the rest is the tree's frame, where the census reports
// nothing.
package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type server struct{}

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
	writeError(w, r, apicode.InternalError, "internal server error")
}

var handlerErrorWriters = map[string]bool{}

func init() {
	for _, writer := range []any{(*server).writeHandlerError, (*server).writeLockError} {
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
	declareCapabilityJudge("POST /api/v2/unread/func-from-map", (*server).judgeFuncFromMap)
	declareCapabilityJudge("POST /api/v2/unread/interface-method", (*server).judgeInterfaceMethod)
	declareCapabilityJudge("POST /api/v2/unread/three-helpers", (*server).judgeThreeHelpers)
	declareCapabilityJudge("POST /api/v2/unread/method-value", (*server).judgeMethodValue)
	declareCapabilityJudge("POST /api/v2/unread/generic-instantiation", (*server).judgeGenericInstantiation)
	declareCapabilityJudge("POST /api/v2/unread/type-param-method", (*server).judgeTypeParamMethod)
	declareCapabilityJudge("POST /api/v2/unread/wait-group", (*server).judgeWaitGroup)
	declareCapabilityJudge("POST /api/v2/unread/goroutine-channel", (*server).judgeGoroutineChannel)
	declareCapabilityJudge("POST /api/v2/unread/judge-unfollowed", (*server).judgeTargetRead)
	declareCapabilityJudge("POST /api/v2/unread/channel-func", (*server).judgeChannelFunc)
	declareCapabilityJudge("POST /api/v2/unread/applied", (*server).judgeApplied)
	declareCapabilityJudge("POST /api/v2/unread/param-named", (*server).judgeParamNamed)
	declareCapabilityJudge("POST /api/v2/unread/param-unnamed", (*server).judgeParamUnnamed)
	declareCapabilityJudge("POST /api/v2/unread/param-variable", (*server).judgeParamVariable)
	declareCapabilityJudge("POST /api/v2/unread/param-local-literal", (*server).judgeParamLocalLiteral)
	declareCapabilityJudge("POST /api/v2/unread/param-returned-closure", (*server).judgeParamReturnedClosure)
	declareCapabilityJudge("POST /api/v2/unread/param-returned-named", (*server).judgeParamReturnedNamed)
	declareCapabilityJudge("POST /api/v2/unread/is-method", (*server).judgeIsMethod)
	declareCapabilityJudge("POST /api/v2/unread/stored-variable", (*server).judgeStoredVariable)
	declareCapabilityJudge("POST /api/v2/unread/test-seam", (*server).judgeTestSeam)
	declareCapabilityJudge("POST /api/v2/unread/deps-unnamed", (*server).judgeDepsUnnamed)
	declareCapabilityJudge("POST /api/v2/unread/deps-named", (*server).judgeDepsNamed)
	declareCapabilityJudge("POST /api/v2/unread/interface-unlisted", (*server).judgeInterfaceUnlisted)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return route.Handler
}

func (s *server) judgeStep(input string) error { return nil }
