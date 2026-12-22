// Package api stands in for the server's package api in the census's layer table tree: the forms
// the census reads a refusal by, routeLayers and judgeStep, which read routeLayerTable
// (route_layers.go), the first skipping the table's third row by its index and handing each row's
// wrap a route of its own, and the second starting at its second row, and the forms of the table,
// of its uses and of a next-layer parameter that rows.go plants.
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
	declareCapabilityJudge("POST /api/v2/layers/layered", (*server).judgeLayered)
}

// routeLayers skips the third row of routeLayerTable by its index, and hands each row's wrap a
// route it builds, not the route it wraps.
func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	handler := route.Handler
	for i := len(routeLayerTable) - 1; i >= 0; i-- {
		layer := routeLayerTable[i]
		if i == 2 {
			continue
		}
		if layer.applies(&route) {
			handler = layer.wrap(s, apiRoute{}, handler)
		}
	}
	return handler
}

// judgeStep judges routeLayerTable's rows from the second, and keeps each row it judges in
// lastJudged, a use of its row but to call the row's fields.
func (s *server) judgeStep(route apiRoute, input string) error {
	for i := 1; i < len(routeLayerTable); i++ {
		layer := routeLayerTable[i]
		if !layer.applies(&route) {
			continue
		}
		lastJudged = layer
		if err := layer.judge(s, input); err != nil {
			return err
		}
	}
	return nil
}

var lastJudged routeLayer
