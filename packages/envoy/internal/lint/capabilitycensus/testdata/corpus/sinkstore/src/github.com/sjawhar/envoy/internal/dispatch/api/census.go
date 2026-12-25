// Package api stands in for the server's package api in the sinkstore tree of the census's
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

type server struct {
	lastFailure   error
	unreadFailure error
	lastValue     any
	lastCode      apicode.Code
	lastErr       error
	rangeErr      error
	attempt       func() error
	fallback      func() error
	relay         func() error
	kept          error
	keptPinned    error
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
	var retired *retiredError
	if errors.As(err, &retired) {
		writeError(w, r, apicode.IssueClosed, err.Error())
		return
	}
	if errors.Is(err, errMarkGone) {
		writeError(w, r, apicode.PreconditionFailed, err.Error())
		return
	}
	if errors.Is(err, errUploadTooLarge) {
		writeError(w, r, apicode.RequestTooLarge, err.Error())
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
	declareCapabilityJudge("POST /api/v2/sinkstore/stored-field", (*server).judgeStoredField)
	declareCapabilityJudge("POST /api/v2/sinkstore/package-var", (*server).judgePackageVar)
	declareCapabilityJudge("POST /api/v2/sinkstore/slice-element", (*server).judgeSliceElement)
	declareCapabilityJudge("POST /api/v2/sinkstore/out-param", (*server).judgeOutParam)
	declareCapabilityJudge("POST /api/v2/sinkstore/any-field", (*server).judgeAnyField)
	declareCapabilityJudge("POST /api/v2/sinkstore/code-field", (*server).judgeCodeField)
	declareCapabilityJudge("POST /api/v2/sinkstore/helper-field", (*server).judgeHelperField)
	declareCapabilityJudge("POST /api/v2/sinkstore/captured", (*server).judgeCaptured)
	declareCapabilityJudge("POST /api/v2/sinkstore/channel", (*server).judgeChannel)
	declareCapabilityJudge("POST /api/v2/sinkstore/recovered", (*server).judgeRecovered)
	declareCapabilityJudge("POST /api/v2/sinkstore/followed", (*server).judgeFollowed)
	declareCapabilityJudge("POST /api/v2/sinkstore/pointer-error", (*server).judgePointerError)
	declareCapabilityJudge("POST /api/v2/sinkstore/stringer", (*server).judgeStringer)
	declareCapabilityJudge("POST /api/v2/sinkstore/wrap-w", (*server).judgeWrapW)
	declareCapabilityJudge("POST /api/v2/sinkstore/wrap-v", (*server).judgeWrapV)
	declareCapabilityJudge("POST /api/v2/sinkstore/range", (*server).judgeRange)
	declareCapabilityJudge("POST /api/v2/sinkstore/decode", (*server).judgeDecode)
	declareCapabilityJudge("POST /api/v2/sinkstore/retry", (*server).judgeRetry)
	declareCapabilityJudge("POST /api/v2/sinkstore/spread", (*server).judgeSpread)
	declareCapabilityJudge("POST /api/v2/sinkstore/kept", (*server).judgeKept)
	declareCapabilityJudge("POST /api/v2/sinkstore/kept-pinned", (*server).judgeKeptPinned)
	declareCapabilityJudge("POST /api/v2/sinkstore/group-wait", (*server).judgeGroupWait)
	declareCapabilityJudge("POST /api/v2/sinkstore/any-field-decode", (*server).judgeAnyFieldDecode)
	declareCapabilityJudge("POST /api/v2/sinkstore/field-unmarshaler", (*server).judgeFieldUnmarshaler)
	declareCapabilityJudge("POST /api/v2/sinkstore/marked-claim", (*server).judgeMarkedClaim)
	declareCapabilityJudge("POST /api/v2/sinkstore/claim-envelope", (*server).judgeClaimEnvelope)
	declareCapabilityJudge("POST /api/v2/sinkstore/stamped", (*server).judgeStamped)
	declareCapabilityJudge("POST /api/v2/sinkstore/format", (*server).judgeFormat)
	declareCapabilityJudge("POST /api/v2/sinkstore/plain-errorf", (*server).judgePlainErrorf)
	declareCapabilityJudge("POST /api/v2/sinkstore/printed-sentinel", (*server).judgePrintedSentinel)
	declareCapabilityJudge("POST /api/v2/sinkstore/indexed-wrap", (*server).judgeIndexedWrap)
	declareCapabilityJudge("POST /api/v2/sinkstore/bad-index-wrap", (*server).judgeBadIndexWrap)
	declareCapabilityJudge("POST /api/v2/sinkstore/stale-mark", (*server).judgeStaleMark)
	declareCapabilityJudge("POST /api/v2/sinkstore/context-err", (*server).judgeContextErr)
	declareCapabilityJudge("POST /api/v2/sinkstore/retry-fallback", (*server).judgeRetryFallback)
	declareCapabilityJudge("POST /api/v2/sinkstore/retry-relay", (*server).judgeRetryRelay)
	declareCapabilityJudge("POST /api/v2/sinkstore/retry-context", (*server).judgeRetryContext)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return route.Handler
}

func (s *server) judgeStep(input string) error { return nil }
