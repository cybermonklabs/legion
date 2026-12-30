package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) replayStatusChange(w http.ResponseWriter, r *http.Request, point core.StatusChangeRecovery, _ []byte) {
	if point.Issue == nil {
		s.writeStatusChangeRefusal(w, r, errors.New("the recovery point of a finished status change holds no answer's issue"), point.Changed)
		return
	}
	s.writeStatusChangeAnswer(w, r, core.StatusChangeAnswer{Issue: *point.Issue, Changed: point.Changed})
}
