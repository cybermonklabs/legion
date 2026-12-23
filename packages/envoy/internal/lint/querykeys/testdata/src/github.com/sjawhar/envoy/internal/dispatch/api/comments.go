package api

import "net/http"

// createComment is the writer factory of the Recovery binding of POST /api/v2/comments: the
// function literal it returns serves the route, so this file serves that route, whose query
// struct names thread, and no other.
func (s *server) createComment(handle recoveryHandle[commentPoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.URL.Query().Get("thread") // allowed: named by the query struct of the route the literal serves
		_ = r.URL.Query().Get("status") // want `^querykeys: comments\.go reads the query key "status"`
	}
}

func (s *server) replayComment(w http.ResponseWriter, r *http.Request, point commentPoint, stored []byte) {
}
