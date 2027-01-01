package usecases

import (
	"context"

	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// HoldOwnListedProject counts the project of a token that writes by its list alone as seen for the rest of the request.
func (s *Server) HoldOwnListedProject(r *http.Request) error {
	caller, _, _ := core.AdmittedCallerOf(r)
	viewer, carried := core.ViewerFrom(r.Context())
	if !carried || !access.WritesByItsListAlone(caller.Credential) {
		return nil
	}
	listed, err := s.CallerProject(r)
	if err == nil {
		apiaccess.HoldListedProject(r.Context(), caller.Credential, viewer, listed.Key())
	}
	return err
}

func (s *Server) documentSocketViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	reader, judged := r.Context().Value(documents.DocumentSocketReaderKey{}).(documents.DocumentSocketReader)
	if !judged || s.Deps.Store == nil {
		return r, model.Viewer{}, false, nil
	}
	epoch := s.SocketAccess.Epoch()
	r = core.RequestWithViewer(r, reader.Actor)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		return r, model.Viewer{}, false, err
	}
	return r.WithContext(context.WithValue(r.Context(), apiaccess.LiveSocketReadKey{}, core.LiveSocketRead{Epoch: epoch, Viewer: &viewer})), viewer, true, nil
}

func SightClassRefusals(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		_, addressed := core.SightRows[route.ProjectOf]
		pathHeld := requestkit.SightReadsPathRow(route.Sight)
		switch {
		case route.Sight == requestkit.SightUnset:
			refused = append(refused, name+": no sight class (its declaration's Sight)")
		case route.Sight == core.SightProjectSettingsForAPI && (route.Method == http.MethodGet || route.ProjectOf != core.ProjectPathProjectForAPI):
			refused = append(refused, name+": classed sightProjectSettings, but is not a write addressed to a project")
		case pathHeld && !addressed:
			refused = append(refused, name+": classed "+route.Sight.String()+", and its path names no row whose sight is read (ProjectOf)")
		case core.CallerKindFactsOf(route.Caller.Kind).NoCredential && route.Sight != core.SightDeploymentForAPI:
			refused = append(refused, name+": a public route answers a caller with no credential, which sees no project's row, and states "+
				route.Sight.String()+", where sightDeployment is the one class it may state")
		case route.Method != http.MethodGet && route.Scope == core.ScopeProjectForAPI && !pathHeld:
			refused = append(refused, name+": a project's write states "+route.Sight.String()+
				", which does not hold the row its path names to its caller (sightPath)")
		case addressed && apiaccess.SightHoldsNoRow(route.Sight):
			refused = append(refused, name+": its path names a project's row, which no "+route.Sight.String()+" route reads")
		case addressed && (route.Sight == core.SightOpenOnlyForAPI || route.Sight == core.SightFilteredForAPI):
			refused = append(refused, name+": its path names a row, which "+route.Sight.String()+
				" serves without reading whether its caller sees that row (sightPath)")
		case route.AdminsReach && !slices.Contains(requestkit.AdminsReachRows, requestkit.ReachPath(route)):
			refused = append(refused, name+": AdminsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's access record (adminsReachRows)")
		case route.AccessAccountsReach && !slices.Contains(requestkit.AccessAccountsReachRows, requestkit.ReachPath(route)):
			refused = append(refused, name+": AccessAccountsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's membership answer (accessAccountsReachRows)")
		case route.Caller.Kind == core.CallerExclusionRosterReaderForAPI &&
			(route.Method != http.MethodGet || route.Version != core.ApiV2 || requestkit.ReachPath(route) != core.ExclusionRosterPattern):
			refused = append(refused, name+": callerExclusionRosterReader lets a caller reach a project it does not see, "+
				"and this route is not the read of a project's exclusion roster at v2")
		case route.PrivacyStoresReach && (route.Caller.Kind != core.CallerPrivacyStoreForAPI || !requestkit.RowHeld(apiaccess.PrivacyStoresReachRows, route.RowAddress().Method, requestkit.ReachPath(route))):
			refused = append(refused, name+": PrivacyStoresReach is permitted only on the read of a project's privacy state and the write of an acknowledgement "+
				"(privacyStoresReachRows) whose caller kind is callerPrivacyStore")
		}
	}
	return refused
}
