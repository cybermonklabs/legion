package api

import (
	"context"
	"net/http"
)

// postUpload writes in a transaction on the request's context.
func (s *server) postUpload(w http.ResponseWriter, r *http.Request) { s.writeComment(r.Context()) }

// replayUpload returns the callback the call that builds the upload's Replay is handed, which
// runs on a repeat and is the one place the route writes bare.
func (s *server) replayUpload(read func(ctx context.Context) error) keyedReplay {
	return func(w http.ResponseWriter, r *http.Request, stored []byte) {
		if read(r.Context()) != nil {
			return
		}
		_ = s.pool.Exec(r.Context(), "update uploads set replayed = true")
	}
}

// replayedUpload reads the upload a repeat answers with.
func (s *server) replayedUpload(ctx context.Context) error {
	_ = s.pool.Query(ctx, "select id from uploads")
	return nil
}
