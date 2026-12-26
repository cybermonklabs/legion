package api

import "net/http"

func (s *server) createComment(handle recoveryHandle[commentPoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.URL.Query().Get("thread")
		_ = r.URL.Query().Get("status") // want `^querykeys: comments\.go reads the query key "status"`
	}
}

func (s *server) replayComment(w http.ResponseWriter, r *http.Request, point commentPoint, stored []byte) {
}
