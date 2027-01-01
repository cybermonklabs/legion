package usecases

import (
	"context"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func (s *Server) controllerAdmissionFor(ctx context.Context, q core.Queryer, route *core.ApiRoute, caller model.Actor, path core.PathValues) (requestkit.ControllerAdmission, bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	resolve, addressed := s.ResolverOf(route.ProjectOf)
	if !addressed || !requestkit.ProvesControllerSession(caller) {
		return requestkit.ControllerAdmission{}, false, nil
	}
	project, _, err := resolve(ctx, q, path)
	if err != nil || project == "" {
		return requestkit.ControllerAdmission{}, false, err
	}
	role, err := core.ControllerRole(ctx, q, core.IssueWriter{Actor: caller, Credential: caller.Credential, CallerProject: core.TieOf(caller)}, project)
	if err != nil || role == "" {
		return requestkit.ControllerAdmission{}, false, err
	}
	return requestkit.ControllerAdmission{Project: project, Session: caller.ID}, true, nil
}

func (s *Server) GateControllerRule(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if requestkit.CallerRuleAlternative(route.Caller) != routing.ControllerRule {
		return handler
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		admission, err := s.controllerScopeRefusal(r.Context(), s.Database(), caller, &mounted, r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		handler(w, requestkit.Of(s.Server).WithControllerAdmission(r, admission))
	}
}

func (s *Server) controllerScopeRefusal(ctx context.Context, q core.Queryer, caller model.Actor, route *core.ApiRoute, path core.PathValues) (*requestkit.ControllerAdmission, error) {
	for _, scope := range requestkit.CallerRuleScopes(route.Caller) {
		if caller.Credential.Holds(scope) {
			continue
		}
		admission, ok, err := s.controllerAdmissionFor(ctx, q, route, caller, path)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, core.MissingScopeError(scope, requestkit.ControllerRuleRefusal(scope, "this route"))
		}
		return &admission, nil
	}
	return nil, nil
}
