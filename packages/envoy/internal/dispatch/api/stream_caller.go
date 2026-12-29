package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
)

func (s *server) whileCallerStands(r *http.Request, read draftstream.Source) draftstream.Source {
	return func(ctx context.Context) (json.RawMessage, bool, error) {
		draft, done, err := read(ctx)
		if err == nil {
			err = s.callerStillResolves(r)
		}
		return draft, done, err
	}
}

func (s *server) sendFrame(w http.ResponseWriter, r *http.Request, format string, args ...any) bool {
	if s.callerStillResolves(r) != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return false
	}
	return http.NewResponseController(w).Flush() == nil
}
