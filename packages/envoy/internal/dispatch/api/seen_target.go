package api

import (
	"context"

	"net/http"

	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *server) withinSeenTarget(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	hides, hidden := (&apiaccess.Server{Server: s.Server}).SeenTargetOf(route, handler)
	if hides == nil {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		r = core.RequestWithViewer(r, caller)
		viewer, err := s.RequestViewer(r.Context())
		if err != nil {
			s.WriteAuthenticationError(w, r, core.ViewerReadRefusal(err))
			return
		}
		if access.SeesEveryRow(viewer) {
			handler(w, r)
			return
		}
		stop := core.AuthTimeOf(r.Context()).Span()
		hide, err := hides(asof.WithoutCut(r.Context()), s.Deps.Store.Pool, r, viewer)
		stop()
		switch {
		case err != nil:
			s.WriteHandlerError(w, r, err)
		case hide:
			hidden(w, r)
		default:
			handler(w, r)
		}
	}
}

var issueTargetRows = map[string]string{"/issues/{key}/comments": http.MethodPost, "/issues/{key}/notice-comments": http.MethodPost}

func misplacedIssueTargets(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if route.TargetsPathIssue && !rowHeld(issueTargetRows, route.Method, strings.TrimPrefix(route.Pattern, core.VersionPrefix(route.Version))) {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}

func (s *server) seenStepTarget(ctx context.Context, q core.Queryer, route *core.ApiRoute, path core.PathValues, viewer model.Viewer) (context.Context, error) {
	hides, _ := (&apiaccess.Server{Server: s.Server}).SeenTargetOf(*route, nil)
	if hides == nil || access.SeesEveryRow(viewer) {
		return ctx, nil
	}
	stop := core.AuthTimeOf(ctx).Span()
	hide, err := hides(asof.WithoutCut(ctx), q, path, viewer)
	stop()
	if err != nil || !hide {
		return ctx, err
	}
	if id, named := access.CanonicalID(path.PathValue("id")); named {
		return access.Hide(ctx, []string{id}, nil), nil
	}
	return access.Hide(ctx, nil, []string{apiaccess.PathIssueKey(path)}), nil
}
