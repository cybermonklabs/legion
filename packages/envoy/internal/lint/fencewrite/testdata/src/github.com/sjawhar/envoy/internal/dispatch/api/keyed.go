package api

import (
	"context"
	"net/http"
)

// keyedRoute is what the keyed layer holds of a route whose declaration names no Replay, and how
// it answers a refusal it decides itself.
type keyedRoute struct {
	replay keyedReplay
	refuse func(w http.ResponseWriter, r *http.Request, err error)
}

// keyedReplays builds the replay of each keyed route whose declaration names none: the upload's
// through a call that returns the callback, which is the one place it writes bare.
func (s *server) keyedReplays() map[string]keyedRoute {
	upload := replayRecovered(s, s.replayKeptUpload(s.replayedUpload))
	return map[string]keyedRoute{
		http.MethodPost + " /api/v1/uploads": {replay: upload},
	}
}

// replayKeptUpload returns the callback that answers a repeat of an upload.
func (s *server) replayKeptUpload(read func(ctx context.Context) error) keyedReplay {
	return func(w http.ResponseWriter, r *http.Request, stored []byte) {
		if read(r.Context()) != nil {
			return
		}
		_ = s.pool.Exec(r.Context(), "update uploads set kept = true")
	}
}
