package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
)

func (s *server) sendFrame(w http.ResponseWriter, r *http.Request, format string, args ...any) bool {
	if s.CallerStillResolves(r) != nil {
		return false
	}
	httpanswer.BeginFrame(w)
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return false
	}
	return http.NewResponseController(w).Flush() == nil
}
