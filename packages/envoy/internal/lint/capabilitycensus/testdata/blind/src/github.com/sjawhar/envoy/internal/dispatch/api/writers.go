package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The writers the census reads a code and a status off that no planted route calls, and the
// /api/v1 declaration the route reader reads beside the rows.

func writeErrorAt(w http.ResponseWriter, r *http.Request, code apicode.Code, status int, message string) {
	writeError(w, r, code, message)
}

func writeVersionedError(w http.ResponseWriter, version string, code apicode.Code, status int, message string) {
	WriteJSON(w, status, message)
}

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }
