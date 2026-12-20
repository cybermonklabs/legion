package api

import "net/http"

type server struct{}

// listIssues is a /api/v1 handler that reads the raw query.
func (s *server) listIssues(w http.ResponseWriter, r *http.Request) {
	_ = r.URL.Query().Get("status")
}

// getRouteIndexV2 is GET /api/v2's handler.
func (s *server) getRouteIndexV2(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}
