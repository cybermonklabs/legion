package api

import "net/http"

func callerInATest(s *server, r *http.Request) bool {
	_, err := s.optionalActor(r)
	_, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
	return err == nil && decided
}
