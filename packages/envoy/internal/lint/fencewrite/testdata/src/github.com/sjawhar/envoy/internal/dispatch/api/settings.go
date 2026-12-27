package api

import "net/http"

// putDefaultAssignee serves a route of the settings scope that names the controller rule, which a
// daemon's write reaches the fence on.
func (s *server) putDefaultAssignee(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "update projects set default_assignee = $1")
}
