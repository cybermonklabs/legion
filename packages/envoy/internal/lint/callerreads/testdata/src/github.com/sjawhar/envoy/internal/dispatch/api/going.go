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
