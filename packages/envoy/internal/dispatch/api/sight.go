package api

import (
	"context"
	"errors"

	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) readsWithItsListedProject(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.holdOwnListedProject(r); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

// holdOwnListedProject counts the project of a token that writes by its list alone as seen for the rest of the request.
func (s *server) holdOwnListedProject(r *http.Request) error {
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

func (s *server) holdToSight(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	if route.Method == http.MethodGet {
		next = s.readsWithItsListedProject(next)
	}
	held := (&apiaccess.Server{Server: s.Server}).RefuseOwnerlessComment(route, (&apiaccess.Server{Server: s.Server}).HoldToSightClass(route, next))
	if route.Method+" "+route.Pattern == "DELETE /api/v2/artifacts/{id}" {
		held = s.ownRemovalFirst(held, next)
	}
	if apiaccess.HoldsEveryCaller(route) {
		return held
	}
	return func(w http.ResponseWriter, r *http.Request) {
		listed, err := s.CallerProject(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if listed.Tied() {
			r, viewer, resolved, err := s.RequestViewerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			if resolved {
				caller, _, _ := core.AdmittedCallerOf(r)
				apiaccess.HoldListedProject(r.Context(), caller.Credential, viewer, listed.Key())
			}
			next(w, r)
			return
		}
		held(w, r)
	}
}

// The repeat of a removed document finds no row that the gate could hold it to. It gets its kept answer if its caller
// removed the document under this key, and everybody else goes on to the gate. Since the key is read before the row, a
// removed document, a hidden one and one that nobody made take the same statements.
func (s *server) ownRemovalFirst(held, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, viewer, resolved, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		if resolved && !access.SeesEveryRow(viewer) {
			own, err := s.removedBefore(r)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if own {
				next(w, r)
				return
			}
		}
		held(w, r)
	}
}

// removedBefore reports whether the document that the path names was removed under the key that the caller sends, and the
// answer is theirs. A person at their own sign-in has the answers of all their tokens, and an agent or a token has its own
// alone. They all share the person's keys, so the login doesn't tell. A document that was only marked deleted answers 204
// too, but that removed nothing: its row stands, and the gate judges the repeat by it.
func (s *server) removedBefore(r *http.Request) (bool, error) {
	key, present, err := core.RequestKeyHeader(r)
	caller, human, admitted := core.AdmittedCallerOf(r)
	if !present || err != nil || !admitted {
		return false, nil
	}
	login := core.RequestKeyLogin(caller, human)
	invocation, err := parseInvocation(r)
	if err != nil {
		return false, nil
	}
	storageKey, found, err := s.resolveInvocationKey(r.Context(), login, invocation, key.Logical)
	if err != nil || !found {
		return false, err
	}
	held, found, err := s.readHeldRequestKey(r.Context(), login, storageKey)
	if err != nil || !found || held.Expired || held.Method != r.Method || held.Path != r.URL.Path || !held.Committed {
		return false, err
	}
	err = s.refuseOtherWriter(r, held)
	if errors.Is(err, errKeptForAnother) {
		return false, nil
	}
	return err == nil, err
}

func sightReadsPathRow(sight core.SightClassForAPI) bool {
	return sight == core.SightPathForAPI || sight == core.SightProjectSettingsForAPI
}

func (s *server) documentSocketViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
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

func sightClassRefusal(route core.ApiRoute, viewer model.Viewer) error {
	if message, held := apiaccess.SightClassMessage(route); held {
		return core.FullMemberRefusal(message, viewer)
	}
	return nil
}

func sightClassRefusals(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		_, addressed := core.SightRows[route.ProjectOf]
		pathHeld := sightReadsPathRow(route.Sight)
		switch {
		case route.Sight == sightUnset:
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
		case route.AdminsReach && !slices.Contains(adminsReachRows, reachPath(route)):
			refused = append(refused, name+": AdminsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's access record (adminsReachRows)")
		case route.AccessAccountsReach && !slices.Contains(accessAccountsReachRows, reachPath(route)):
			refused = append(refused, name+": AccessAccountsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's membership answer (accessAccountsReachRows)")
		case route.Caller.Kind == core.CallerExclusionRosterReaderForAPI &&
			(route.Method != http.MethodGet || route.Version != core.ApiV2 || reachPath(route) != core.ExclusionRosterPattern):
			refused = append(refused, name+": callerExclusionRosterReader lets a caller reach a project it does not see, "+
				"and this route is not the read of a project's exclusion roster at v2")
		case route.PrivacyStoresReach && (route.Caller.Kind != core.CallerPrivacyStoreForAPI || !rowHeld(privacyStoresReachRows, route.Method, reachPath(route))):
			refused = append(refused, name+": PrivacyStoresReach is permitted only on the read of a project's privacy state and the write of an acknowledgement "+
				"(privacyStoresReachRows) whose caller kind is callerPrivacyStore")
		}
	}
	return refused
}

var (
	adminsReachRows         = []string{"/projects/{key}/access", "/projects/{key}/access/persons/{email}"}
	accessAccountsReachRows = []string{"/projects/{key}/membership"}
	privacyStoresReachRows  = map[string]string{core.ProjectPrivacyStatePattern: http.MethodGet, core.ProjectPrivacyAckPattern: http.MethodPut}
)

func rowHeld(rows map[string]string, method, path string) bool {
	held, named := rows[path]
	return named && held == method
}

func reachPath(route core.ApiRoute) string {
	path, ok := strings.CutPrefix(route.Pattern, core.VersionPrefix(route.Version))
	if !ok || route.Sight != core.SightPathForAPI || route.ProjectOf != core.ProjectPathProjectForAPI {
		return ""
	}
	return path
}
