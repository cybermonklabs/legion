package usecases

import (
	"context"

	"net/http"
	"slices"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) documentSocketViewer(r *http.Request) (*http.Request, error) {
	reader, judged := r.Context().Value(documents.DocumentSocketReaderKey{}).(documents.DocumentSocketReader)
	if !judged || s.Deps.Store == nil {
		return r, nil
	}
	epoch := s.SocketAccess.Epoch()
	r = core.RequestWithViewer(r, reader.Actor)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		return r, err
	}
	return r.WithContext(context.WithValue(r.Context(), apiaccess.LiveSocketReadKey{}, core.LiveSocketRead{Epoch: epoch, Viewer: &viewer})), nil
}

func SightClassRefusals(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		_, addressed := core.SightRows[route.ProjectOf]
		pathHeld := requestkit.SightReadsPathRow(route.Sight)
		switch {
		case route.Sight == routing.SightUnset:
			refused = append(refused, name+": no sight class (its declaration's Sight)")
		case route.Sight == routing.SightProjectSettings && (route.Method == http.MethodGet || route.ProjectOf != routing.ProjectPathProject):
			refused = append(refused, name+": classed sightProjectSettings, but is not a write addressed to a project")
		case pathHeld && !addressed:
			refused = append(refused, name+": classed "+route.Sight.String()+", and its path names no row whose sight is read (ProjectOf)")
		case core.CallerKindFactsOf(route.Caller.Kind).NoCredential && route.Sight != routing.SightDeployment:
			refused = append(refused, name+": a public route answers a caller with no credential, which sees no project's row, and states "+
				route.Sight.String()+", where sightDeployment is the one class it may state")
		case route.Method != http.MethodGet && route.Scope == routing.ScopeProject && !pathHeld:
			refused = append(refused, name+": a project's write states "+route.Sight.String()+
				", which does not hold the row its path names to its caller (sightPath)")
		case addressed && apiaccess.SightHoldsNoRow(route.Sight):
			refused = append(refused, name+": its path names a project's row, which no "+route.Sight.String()+" route reads")
		case addressed && (route.Sight == routing.SightOpenOnly || route.Sight == routing.SightFiltered):
			refused = append(refused, name+": its path names a row, which "+route.Sight.String()+
				" serves without reading whether its caller sees that row (sightPath)")
		case route.SightInSnapshot && (route.Method != http.MethodGet || route.Sight != core.SightPathForAPI):
			refused = append(refused, name+": SightInSnapshot moves the reading of the row that a sightPath read names into that read's snapshot, "+
				"and this route is a "+route.Method+" classed "+route.Sight.String())
		case route.SightInSnapshot && (route.AdminsReach || route.PrivacyStoresReach || route.AccessAccountsReach ||
			route.Caller.Kind == core.CallerExclusionRosterReaderForAPI):
			refused = append(refused, name+": SightInSnapshot asks every caller whether it sees the row, and this route lets a caller reach a project "+
				"that it does not see (AdminsReach, PrivacyStoresReach, AccessAccountsReach or callerExclusionRosterReader)")
		case route.SightInSnapshot && !apiaccess.ReadsItsRowInSnapshot(route):
			refused = append(refused, name+": SightInSnapshot asks about one row of the kind that ProjectOf names, "+
				"and the hidden-target check reads another for this route (WithinSeenTarget)")
		case route.FullMembersOnly && route.Sight == routing.SightOpenOnly:
			refused = append(refused, name+": FullMembersOnly repeats what "+route.Sight.String()+" says")
		case route.AdminsReach && !slices.Contains(requestkit.AdminsReachRows, requestkit.ReachPath(route)):
			refused = append(refused, name+": AdminsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's access record (adminsReachRows)")
		case route.AccessAccountsReach && !slices.Contains(requestkit.AccessAccountsReachRows, requestkit.ReachPath(route)):
			refused = append(refused, name+": AccessAccountsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's membership answer (accessAccountsReachRows)")
		case route.Caller.Kind == routing.CallerExclusionRosterReader &&
			(route.Method != http.MethodGet || route.Version != core.ApiV2 || requestkit.ReachPath(route) != core.ExclusionRosterPattern):
			refused = append(refused, name+": callerExclusionRosterReader lets a caller reach a project it does not see, "+
				"and this route is not the read of a project's exclusion roster at v2")
		case route.PrivacyStoresReach && (route.Caller.Kind != routing.CallerPrivacyStore || !requestkit.RowHeld(apiaccess.PrivacyStoresReachRows, route.RowAddress().Method, requestkit.ReachPath(route))):
			refused = append(refused, name+": PrivacyStoresReach is permitted only on the read of a project's privacy state and the write of an acknowledgement "+
				"(privacyStoresReachRows) whose caller kind is callerPrivacyStore")
		}
	}
	return refused
}
