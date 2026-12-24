// Package api stands in for the server's package api in the mapping tree of the census's
// corpus: the forms the census reads a refusal by, routeLayers and judgeStep, and the routes whose
// handlers and judges the tree's rows (rows*.go) plant their forms in. Each function a row names
// carries a "// corpus: <kind>/<form>" line; the rest is the tree's frame, where the census reports
// nothing.
package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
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
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NotFound, "no such row")
		return
	}
	if errors.Is(err, errRowRetired) {
		writeError(w, r, apicode.IssueClosed, err.Error())
		return
	}
	writeError(w, r, apicode.InternalError, "internal server error")
}

var handlerErrorWriters = map[string]bool{}

func init() {
	for _, writer := range []any{(*server).writeHandlerError, (*server).writeAdmittedError, (*server).writeThirdHelperError, (*server).writeInterfaceHelperError, (*server).writeBranchUnreadableError, (*server).writeOutOfModuleUnnamedError, (*server).writeOutOfModuleNamedError} {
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
	declareCapabilityJudge("POST /api/v2/mapping/admitted", (*server).judgeAdmitted)
	declareCapabilityJudge("POST /api/v2/mapping/third-helper", (*server).judgeThirdHelper)
	declareCapabilityJudge("POST /api/v2/mapping/interface-helper", (*server).judgeInterfaceHelper)
	declareCapabilityJudge("POST /api/v2/mapping/branch-unreadable", (*server).judgeBranchUnreadable)
	declareCapabilityJudge("POST /api/v2/mapping/out-of-module-unnamed", (*server).judgeOutOfModuleUnnamed)
	declareCapabilityJudge("POST /api/v2/mapping/out-of-module-named", (*server).judgeOutOfModuleNamed)
	declareCapabilityJudge("POST /api/v2/mapping/inline-23505", (*server).judgeInline23505)
	declareCapabilityJudge("POST /api/v2/mapping/unnamed-constraint", (*server).judgeUnnamedConstraint)
	declareCapabilityJudge("POST /api/v2/mapping/named-constraint", (*server).judgeNamedConstraint)
	declareCapabilityJudge("POST /api/v2/mapping/sentinel-alias", (*server).judgeSentinelAlias)
	declareCapabilityJudge("POST /api/v2/mapping/body-row", (*server).judgeBodyRow)
	declareCapabilityJudge("POST /api/v2/mapping/judged-row", (*server).judgeJudgedRow)
	declareCapabilityJudge("POST /api/v2/mapping/querier-row", (*server).judgeQuerierRow)
	declareCapabilityJudge("POST /api/v2/mapping/judged-querier-row", (*server).judgeJudgedQuerierRow)
	declareCapabilityJudge("POST /api/v2/mapping/row-querier-row", (*server).judgeRowQuerierRow)
	declareCapabilityJudge("POST /api/v2/mapping/shaped-querier-row", (*server).judgeShapedQuerierRow)
	declareCapabilityJudge("POST /api/v2/mapping/optional-title", (*server).judgeOptionalTitle)
	declareCapabilityJudge("POST /api/v2/mapping/title-equal", (*server).judgeTitleEqual)
	declareCapabilityJudge("POST /api/v2/mapping/title-unless", (*server).judgeTitleUnless)
	declareCapabilityJudge("POST /api/v2/mapping/locked-title", (*server).judgeLockedTitle)
	declareCapabilityJudge("POST /api/v2/mapping/collected", (*server).judgeCollected)
	declareCapabilityJudge("POST /api/v2/mapping/batch-title", (*server).judgeBatchTitle)
	declareCapabilityJudge("POST /api/v2/mapping/collected-titles", (*server).judgeCollectedTitles)
	declareCapabilityJudge("POST /api/v2/mapping/judged-batch-title", (*server).judgeJudgedBatchTitle)
	declareCapabilityJudge("POST /api/v2/mapping/batch-title-or-not", (*server).judgeBatchTitleOrNot)
	declareCapabilityJudge("POST /api/v2/mapping/tx-func", (*server).judgeTxFunc)
	declareCapabilityJudge("POST /api/v2/mapping/tx-func-exec", (*server).judgeTxFuncExec)
	declareCapabilityJudge("POST /api/v2/mapping/now", (*server).judgeNow)
	declareCapabilityJudge("POST /api/v2/mapping/series", (*server).judgeSeries)
	declareCapabilityJudge("POST /api/v2/mapping/row-count", (*server).judgeRowCount)
	declareCapabilityJudge("POST /api/v2/mapping/never", (*server).judgeNever)
	declareCapabilityJudge("POST /api/v2/mapping/clock", (*server).judgeClock)
	declareCapabilityJudge("POST /api/v2/mapping/pending-state", (*server).judgePendingState)
	declareCapabilityJudge("POST /api/v2/mapping/series-sum", (*server).judgeSeriesSum)
	declareCapabilityJudge("POST /api/v2/mapping/locked-count", (*server).judgeLockedCount)
	declareCapabilityJudge("POST /api/v2/mapping/title-past-equality", (*server).judgeTitlePastEquality)
	declareCapabilityJudge("POST /api/v2/mapping/title-then-owner", (*server).judgeTitleThenOwner)
	declareCapabilityJudge("POST /api/v2/mapping/insert-row-key", (*server).judgeInsertRowKey)
	declareCapabilityJudge("POST /api/v2/mapping/count-series", (*server).judgeCountSeries)
	declareCapabilityJudge("POST /api/v2/mapping/one-row-pinned", (*server).judgeOneRowPinned)
	declareCapabilityJudge("POST /api/v2/mapping/one-row-edited", (*server).judgeOneRowEdited)
	declareCapabilityJudge("POST /api/v2/mapping/comment-artifact", (*server).judgeCommentArtifact)
	declareCapabilityJudge("POST /api/v2/mapping/comment-artifact-title", (*server).judgeCommentArtifactTitle)
	declareCapabilityJudge("POST /api/v2/mapping/handed-rank", (*server).judgeHandedRank)
	declareCapabilityJudge("POST /api/v2/mapping/handed-rank-of", (*server).judgeHandedRankOf)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return route.Handler
}

func (s *server) judgeStep(input string) error { return nil }
