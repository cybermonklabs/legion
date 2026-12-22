// Package api stands in for the server's package api: the forms the census reads a refusal by,
// routeLayers, two routes' handlers and judges, a stop of each shape with a refusal, a caller or a
// test of an error planted beside it that the stop does not hold (decode.go, writer.go, retry.go,
// keyed.go, limits.go, filter.go, group.go and plantstore), and Drops stops (trees.go).
// writeErrorAt makes a refusal its writer stop does not hold; handleA writes a 403 with no code.
package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

type server struct {
	store    *plantstore.Store
	detached detachedWork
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

func refusalPair(r *http.Request, code apicode.Code) (string, int) { return r.Method, 0 }

func WriteJSON(w http.ResponseWriter, status int, body any) { w.WriteHeader(status) }

func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	name, status := refusalPair(r, code)
	WriteJSON(w, status, name+message)
}

func writeErrorAt(w http.ResponseWriter, r *http.Request, code apicode.Code, status int, message string) {
	if status == 0 {
		writeError(w, r, apicode.InvalidBody, "a status the writer refuses")
		return
	}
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
	var locked *plantstore.LockedError
	if errors.As(err, &locked) {
		writeError(w, r, apicode.PreconditionFailed, err.Error())
		return
	}
	var foreign *plantstore.ForeignError
	if errors.As(err, &foreign) {
		writeError(w, r, apicode.ProjectScope, err.Error())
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
	declareCapabilityJudge("POST /api/v2/stops/a", (*server).judgeA)
	declareCapabilityJudge("POST /api/v2/stops/b", (*server).judgeB)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return s.readBody(route.Handler)
}

func (s *server) handleA(w http.ResponseWriter, r *http.Request) {
	if r.Method == "forbidden" {
		WriteJSON(w, http.StatusForbidden, "this write is forbidden")
		return
	}
	answer := &answerWriter{ResponseWriter: w, r: r, limit: 64}
	answer.begin(len(r.Method), r.Method == "closed")
	answer.refuseClosed(r.Method == "closed")
	s.logTrees(r.Method)
	if _, err := readBlocks(r.Context(), r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for _, err := range []error{s.retryWrite(r.Method), s.settleKey(r.Method), s.store.Hold(r.Method), s.store.Note(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) handleB(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{
		s.store.Stamp(r.Method),
		s.store.Lock(r.Method),
		s.createProject(r.Method),
		refuseForeignProject(r.Method),
		s.limitName(r.Method),
		s.stampOrSkip(r.Method),
		s.readBoth([]string{r.Method}),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeA(input string) (*ruleAtCall, error) {
	if input == "held" {
		return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Hold), nil
	}
	return nil, nil
}

func (s *server) judgeB(input string) (*ruleAtCall, error) { return nil, nil }

// newServer builds the server at construction, which no route walks: the check it hands
// plantstore.NewStore runs beneath plantstore.Store.Lock on every walk that calls it.
func newServer() *server { return &server{store: plantstore.NewStore(plantstore.LockedName)} }
