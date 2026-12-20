package api

import "net/http"

// Package api imports no package that implements context.Context, but the server links one
// (internal/dispatch/clock, which cmd/dispatch imports), so a request's ctx.Err() can be its error.
// corpus: sink/ctx-err-served-module-context
func (s *server) handleContextErr(w http.ResponseWriter, r *http.Request) {
	if err := r.Context().Err(); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeContextErr(input string) (*ruleAtCall, error) { return nil, nil }
