package api

import (
	"fmt"
	"net/http"
)

// corpus+: sink/writer-fallback-refuses
func (s *server) handleFallback(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Key") == "" {
		s.writeHandlerError(w, r, fmt.Errorf("no key on %s", r.URL.Path))
	}
}

func (s *server) judgeFallback(input string) (*ruleAtCall, error) { return nil, nil }
