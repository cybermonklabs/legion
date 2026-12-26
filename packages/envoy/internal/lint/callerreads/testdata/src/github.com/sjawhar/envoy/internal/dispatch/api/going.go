package api

import "net/http"

type goingGrant struct {
	login string
}

func (s *server) goingGrantOf(r *http.Request, caller actor) (goingGrant, error) {
	if _, err := s.deps.Identity.Login(r); err != nil {
		return goingGrant{}, err
	}
	return goingGrant{login: caller.ID}, nil
}

func (s *server) keepGoingReview(r *http.Request, caller actor) (goingGrant, error) {
	_ = r.Context().Value(resolvedCallerKey{}) // want `server\.keepGoingReview reads resolvedCallerKey\{\} from the request's context, and its entry of callerreads\.Allowed permits no direct reads`

	_, _ = s.deps.Identity.Login(r) // want `server\.keepGoingReview reads Deps\.Identity, the identity resolver, and its entry of callerreads\.Allowed permits no direct reads`
	return s.goingGrantOf(r, caller)
}
