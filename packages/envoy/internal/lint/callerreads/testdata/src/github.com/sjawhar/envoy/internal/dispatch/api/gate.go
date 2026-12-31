package api

import (
	"context"
	"net/http"
)

func (s *server) gateCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, err := s.optionalActor(r)
		if err != nil || !decidesTheRule(caller) {
			http.Error(w, "refused", http.StatusUnauthorized)
			return
		}
		if _, err := s.wrappedLogin(r); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		_ = s.principalOf(r)
		next(w, r.WithContext(context.WithValue(r.Context(), admittedCallerKey{}, caller)))
	}
}

func decidesTheRule(caller actor) bool {
	return caller.ID != ""
}

func (s *server) wrappedLogin(r *http.Request) (string, error) {
	if _, err := s.optionalActor(r); err != nil { // want `server\.wrappedLogin calls server\.optionalActor, which resolves the request's caller, and its entry of callerreads\.Allowed names its callers server\.gateCaller`
		return "", err
	}
	return s.signInLogin(r)
}

func (s *server) principalOf(r *http.Request) string {
	login, _ := s.deps.Identity.Login(r)
	if _, err := s.deps.BrokerTokens.Verify(r); err != nil { // want `server\.principalOf reads Deps\.BrokerTokens, a verifier of the request's credential, and its entry of callerreads\.Allowed holds it to reading Deps\.Identity`
		return ""
	}
	return login
}

func (s *server) mount(next http.HandlerFunc) http.HandlerFunc {
	return s.gateCaller(next)
}

func refusesRunGrant(s *server, r *http.Request) bool {
	caller, _ := admittedCallerOf(r)
	_, err := s.goingGrantOf(r, caller)
	if err == nil {
		_, err = s.keepGoingReview(r, caller)
	}
	return err != nil
}
