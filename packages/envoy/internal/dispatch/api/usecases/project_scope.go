package usecases

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) ResolverOf(of routing.ProjectPath) (core.ProjectResolver, bool) {
	switch of {
	case routing.ProjectPathIssue:
		return requestkit.Of(s.Server).ProjectOfIssue, true
	case routing.ProjectPathProject:
		return requestkit.Of(s.Server).ProjectOfProject, true
	case routing.ProjectPathArtifact:
		return requestkit.Of(s.Server).ProjectOfArtifact, true
	case routing.ProjectPathAsk:
		return requestkit.Of(s.Server).ProjectOfAsk, true
	case routing.ProjectPathComment:
		return (&conversations.Server{Server: s.Server}).ProjectOfComment, true
	case routing.ProjectPathMessage:
		return s.projectOfMessage, true
	case routing.ProjectPathResult:
		return requestkit.Of(s.Server).ProjectOfCheckResult, true
	}
	return nil, false
}

func (s *Server) projectResolverFor(route core.ApiRoute) (core.ProjectResolver, bool) {
	if hook := route.Hooks.Project; hook != nil {
		return hookResolver(hook), true
	}
	return s.ResolverOf(route.ProjectOf)
}

func hookResolver(hook func(context.Context, routing.PathValues) (string, bool, error)) core.ProjectResolver {
	return func(ctx context.Context, _ core.Queryer, path core.PathValues) (string, bool, error) {
		return hook(ctx, path)
	}
}

func (s *Server) SecondProjectResolverFor(route core.ApiRoute) core.ProjectResolver {
	if route.ProjectOf == routing.ProjectPathResult {
		return checks.ProjectOfRetractedCheck
	}
	return nil
}

func (s *Server) projectOfMessage(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	return conversations.CommentProject(ctx, q, path.PathValue("id"))
}

func (s *Server) WithinProjectScope(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Scope != routing.ScopeProject && route.Scope != routing.ScopeDeployment {
		return handler
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		caller, broker, err := s.BrokerCredentialActor(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		tie := core.TieOf(caller)
		if !broker || !tie.Tied() {
			handler(w, r)
			return
		}
		viewed := r
		if err := s.projectScopeRefusal(r.Context(), s.Database(), tie, caller.Credential, func(context.Context) (model.Viewer, error) {
			viewed = core.RequestWithViewer(viewed, caller)
			return s.RequestViewer(viewed.Context())
		}, &mounted, r); err != nil {
			s.WriteHandlerError(w, viewed, err)
			return
		}
		handler(w, viewed)
	}
}

// HeldToItsProject reports whether the kind of token holds its write at route to the one project that it names,
// whatever else its person sees: a token for results at every route, and a delegated one at each that does not state
// DelegationRead. The scope gate asks the route's Scope and OwnProjectOnly beside it.
func HeldToItsProject(token *model.Credential, route *core.ApiRoute) bool {
	return token != nil && token.ResultsOnly || writesByDelegation(token, route)
}

func writesByDelegation(token *model.Credential, route *core.ApiRoute) bool {
	return token != nil && token.Delegated && !route.DelegationRead
}

func (s *Server) projectScopeRefusal(
	ctx context.Context,
	q core.Queryer,
	callerProject core.ProjectTie,
	token *model.Credential,
	viewer func(context.Context) (model.Viewer, error),
	route *core.ApiRoute,
	path core.PathValues,
) error {
	if !callerProject.Tied() {
		return nil
	}
	switch route.Scope {
	case routing.ScopeProject:
	case routing.ScopeDeployment:
		method, pattern := route.CalledAddress()
		return core.Errorf(apicode.ProjectScopeDeployment,
			"this request's credential names %s, and %s %s belongs to the deployment rather than to a project",
			callerProject.Named(), method, pattern)
	default:
		return nil
	}
	delegatedWrite := writesByDelegation(token, route)
	resolve, addressed := s.projectResolverFor(*route)
	if !addressed {
		return core.OutsideScopeRefusal(callerProject, delegatedWrite)
	}
	reads, err := viewer(ctx)
	if err != nil {
		return fmt.Errorf("read which projects the caller reads: %w", err)
	}
	if conversations.AnswersDelivery(*route) {
		if bySession, err := conversations.AnsweredBySession(ctx, q, path.PathValue("id"), reads); err != nil || bySession {
			return err
		}
	}
	reader := reads
	reader.Restricted = reads.Restricted || HeldToItsProject(token, route) || route.OwnProjectOnly
	credential := callerProject.Credential(reader, token)
	stop := core.AuthTimeOf(ctx).Span()
	belongsTo, private, err := resolve(ctx, q, path)
	stop()
	if err != nil {
		return fmt.Errorf("read the project of the write's target: %w", err)
	}
	if belongsTo == "" || access.HidesTarget(ctx, path.PathValue("id"), path.PathValue("key")) || !access.CredentialCovers(credential, belongsTo, private) {
		return core.OutsideScopeRefusal(callerProject, delegatedWrite)
	}
	// A restricted member's token is held to what its person reads on a private target, so a private
	// project they are not listed on gets the refusal of a missing one whatever the token lists. A
	// full member's token writes by its list there (R3).
	if (route.HidesRow != nil || private && reads.Restricted) && !reads.Reads(belongsTo) {
		return core.OutsideScopeRefusal(callerProject, delegatedWrite)
	}
	if second := s.SecondProjectResolverFor(*route); second != nil {
		stop := core.AuthTimeOf(ctx).Span()
		checkProject, checkPrivate, err := second(ctx, q, path)
		stop()
		if err != nil {
			return fmt.Errorf("read the project of the retracted check: %w", err)
		}
		if checkProject == "" || !access.CredentialCovers(credential, checkProject, checkPrivate) ||
			(route.HidesRow != nil || checkPrivate && reads.Restricted) && !reads.Reads(checkProject) {
			return core.OutsideScopeRefusal(callerProject, delegatedWrite)
		}
	}
	return nil
}

func (s *Server) UndecidableWrites(routes []core.ApiRoute) []string {
	var undecidable []string
	for _, route := range routes {
		if route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		switch route.Scope {
		case routing.ScopeSession, routing.ScopeDeployment, routing.ScopeProjectInBody, routing.ScopeNoWrite:
		case routing.ScopeProject:
			if _, addressed := s.projectResolverFor(route); !addressed {
				undecidable = append(undecidable, name+": classed as a project's write, but its address names no object whose project can be resolved")
			}
		default:
			source := "routeDecl.WriteClass"
			if route.Columns {
				source = "its Scope column"
			}
			undecidable = append(undecidable, name+": no write class ("+source+")")
		}
	}
	return undecidable
}
