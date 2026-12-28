package api

import "net/http"

type identityResolver interface {
	Login(r *http.Request) (string, error)
}

type verifier interface {
	Verify(r *http.Request) (string, error)
}

type identityCache interface {
	ForgetToken(id string)
	ForgetLogin(login string)
	Session(login string) (int64, bool)
}

type Deps struct {
	Identity      identityResolver
	IdentityCache identityCache
	AgentTokens   verifier
	OIDC          verifier
	BrokerTokens  verifier
}

type server struct {
	deps             Deps
	brokerTokenCheck func(*http.Request) error
}

type actor struct {
	ID string
}

type resolvedCallerKey struct{}

type resolvedCaller struct {
	actor actor
	err   error
}

type admittedCallerKey struct{}

func (s *server) optionalActor(r *http.Request) (actor, error) {
	if caller, ok := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); ok {
		return caller.actor, caller.err
	}
	login, err := s.signInLogin(r)
	return actor{ID: login}, err
}

func (s *server) signInLogin(r *http.Request) (string, error) {
	return s.deps.Identity.Login(r)
}

func admittedCallerOf(r *http.Request) (actor, bool) {
	caller, ok := r.Context().Value(admittedCallerKey{}).(actor)
	return caller, ok
}
