package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// lockContext is a module type that implements context.Context, its other methods promoted from
// the embedded Context, so a context's Err can be a module error.
type lockContext struct {
	context.Context
	err error
}

func (c lockContext) Err() error { return c.err }

// withLock gives a request a context whose Err is a mapped refusal.
// corpus+: sink/ctx-err-with-module-context
func withLock(r *http.Request) *http.Request {
	return r.WithContext(lockContext{Context: r.Context(), err: errorf(apicode.IssueClaimed, "the row is locked")})
}

// corpus: sink/ctx-err-with-module-context
func (s *server) handleContextErr(w http.ResponseWriter, r *http.Request) {
	if err := r.Context().Err(); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeContextErr(input string) (*ruleAtCall, error) { return nil, nil }
