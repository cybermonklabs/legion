package api

import "net/http"

// listPeople serves GET /api/v1/people, whose query struct names offset.
func (s *server) listPeople(w http.ResponseWriter, r *http.Request) {
	_ = r.URL.Query().Get("offset") // allowed: named by its route's query struct
}
