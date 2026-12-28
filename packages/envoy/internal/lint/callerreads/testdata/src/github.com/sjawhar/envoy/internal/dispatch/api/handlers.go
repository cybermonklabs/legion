package api

import (
	"context"
	"net/http"
)

func (s *server) getProfile(w http.ResponseWriter, r *http.Request) {
	caller, err := s.optionalActor(r) // want `server\.getProfile calls server\.optionalActor, which resolves the request's caller, and its entry of callerreads\.Allowed names its callers server\.gateCaller`
	if err != nil {
		return
	}
	w.Write([]byte(caller.ID))
}

func (s *server) getLogin(w http.ResponseWriter, r *http.Request) {
	login, _ := s.signInLogin(r) // want `server\.getLogin calls server\.signInLogin, which resolves the request's caller`
	w.Write([]byte(login))
}

func decidedBefore(r *http.Request) bool {
	_, ok := r.Context().Value(resolvedCallerKey{}).(resolvedCaller) // want `decidedBefore resolves the request's caller \(reads resolvedCallerKey\{\} from the request's context\)`
	return ok
}

func serveAs(ctx context.Context, caller resolvedCaller) context.Context {
	return context.WithValue(ctx, resolvedCallerKey{}, caller) // want `serveAs resolves the request's caller \(writes resolvedCallerKey\{\} on the request's context\)`
}

func (s *server) resolverOf() func(*http.Request) (actor, error) {
	return s.optionalActor // want `server\.resolverOf takes server\.optionalActor as a value, which resolves the request's caller`
}

func (s *server) createRun(w http.ResponseWriter, r *http.Request) {
	caller, _ := admittedCallerOf(r)
	if _, err := s.goingGrantOf(r, caller); err != nil { // want `server\.createRun calls server\.goingGrantOf, which resolves the request's caller, and its entry of callerreads\.Allowed names its callers refusesRunGrant`
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (s *server) getAdmitted(w http.ResponseWriter, r *http.Request) {
	if caller, ok := admittedCallerOf(r); ok {
		w.Write([]byte(caller.ID))
	}
}

func (s *server) getWrapped(w http.ResponseWriter, r *http.Request) {
	login, _ := s.wrappedLogin(r) // want `server\.getWrapped calls server\.wrappedLogin, which resolves the request's caller, and its entry of callerreads\.Allowed names its callers server\.gateCaller`
	w.Write([]byte(login))
}

func (s *server) helperLogin(r *http.Request) string {
	login, _ := s.signInLogin(r) // want `server\.helperLogin calls server\.signInLogin, which resolves the request's caller`
	return login
}

func (s *server) getThroughHelper(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte(s.helperLogin(r)))
}

func decidedByAVariable(r *http.Request) bool {
	var key resolvedCallerKey
	_, ok := r.Context().Value(key).(resolvedCaller) // want `decidedByAVariable resolves the request's caller \(reads resolvedCallerKey\{\} from the request's context\)`
	return ok
}

func (s *server) getBrokerCaller(w http.ResponseWriter, r *http.Request) {
	caller, _ := s.deps.BrokerTokens.Verify(r) // want `server\.getBrokerCaller resolves the request's caller \(reads Deps\.BrokerTokens, a verifier of the request's credential\)`
	w.Write([]byte(caller))
}

func (s *server) forgetCachedToken(id string) {
	s.deps.IdentityCache.ForgetToken(id)
}

func (s *server) forgetCachedLogin(login string) {
	s.deps.IdentityCache.ForgetLogin(login)
}

func (s *server) getCachedSession(login string) (int64, bool) {
	return s.deps.IdentityCache.Session(login) // want `server\.getCachedSession resolves the request's caller \(reads Deps\.IdentityCache, a verifier of the request's credential\)`
}

func (s *server) vouchedLogin(r *http.Request) string {
	login, _ := s.signInLogin(r) // want `server\.vouchedLogin resolves the request's caller \(calls server\.signInLogin\), which names it as a caller, and neither callerreads\.Allowed nor callerreads\.Exempt names it`
	return login
}

func (s *server) getVouched(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte(s.vouchedLogin(r)))
}

func (s *server) checkBrokerToken(r *http.Request) error {
	return s.brokerTokenCheck(r) // want `server\.checkBrokerToken resolves the request's caller \(reads server\.brokerTokenCheck, the sockets' check of a broker token\)`
}

func decidedByAMethodExpression(ctx context.Context) bool {
	var key resolvedCallerKey
	_, ok := context.Context.Value(ctx, key).(resolvedCaller) // want `decidedByAMethodExpression resolves the request's caller \(names resolvedCallerKey\{\}, the context key of a caller decided before the gate\)`
	return ok
}

func (s *server) decideAgain(r *http.Request) bool {
	caller, _ := admittedCallerOf(r)
	return decidesTheRule(caller) // want `server\.decideAgain calls decidesTheRule, which decides the caller rule callerMadeUp \(a made-up rule\); only server\.gateCaller call it`
}
