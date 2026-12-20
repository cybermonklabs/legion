package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A second error writer that maps an error by its message text, which no errors.As, errors.Is or
// == target names: a constant fmt.Errorf whose text holds "locked" is answered 409.

// corpus: sink/writer-maps-by-message
func (s *server) writeByMessage(w http.ResponseWriter, r *http.Request, err error) {
	if strings.Contains(err.Error(), "locked") {
		writeError(w, r, apicode.IssueClaimed, err.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// corpus+: sink/writer-maps-by-message
func (s *server) handleByMessage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Key") == "" {
		s.writeByMessage(w, r, fmt.Errorf("the row is locked"))
	}
}

func (s *server) judgeByMessage(input string) (*ruleAtCall, error) { return nil, nil }
