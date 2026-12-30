package api

import (
	"context"

	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func holdListedProject(ctx context.Context, viewer model.Viewer, listed string) {
	if lazy, carried := ctx.Value(core.RequestViewerKey{}).(*core.LazyViewer); carried {
		core.HoldListed(lazy, viewer, listed)
	}
}

func seenReferences(ctx context.Context, q store.Queryer, read refs.References) (refs.References, error) {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return read, nil
	}
	direct, err := directPostLinks(ctx, q, read.Links, read.LinkedFrom)
	if err != nil {
		return refs.References{}, err
	}
	noProject := func(link model.ReferenceLink) bool { return link.Node.Project == "" && !direct[link.Node.ID] }
	read.Links = slices.DeleteFunc(slices.Clone(read.Links), noProject)
	read.LinkedFrom = slices.DeleteFunc(slices.Clone(read.LinkedFrom), noProject)
	return read, nil
}

func directPostLinks(ctx context.Context, q store.Queryer, lists ...[]model.ReferenceLink) (map[string]bool, error) {
	var ids []string
	for _, links := range lists {
		for _, link := range links {
			if link.Node.Kind == string(refs.ItemComment) && link.Node.Project == "" {
				ids = append(ids, link.Node.ID)
			}
		}
	}
	return core.DirectPostIDs(ctx, q, ids)
}

func seenOutgoing(ctx context.Context, outgoing []model.OutgoingReference) []model.OutgoingReference {
	seen := core.ReferenceSeen(ctx)
	return slices.DeleteFunc(outgoing, func(edge model.OutgoingReference) bool {
		return edge.Artifact != nil && !seen(edge.Artifact.Project)
	})
}

func seenReferencedBy(ctx context.Context, q store.Queryer, referencedBy []model.ReferencedBy) ([]model.ReferencedBy, error) {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return referencedBy, nil
	}
	var ids []string
	for _, edge := range referencedBy {
		if edge.Kind == string(refs.ItemComment) && edge.Project == "" {
			ids = append(ids, edge.ID)
		}
	}
	direct, err := core.DirectPostIDs(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	seen := core.ReferenceSeen(ctx)
	return slices.DeleteFunc(referencedBy, func(edge model.ReferencedBy) bool { return !seen(edge.Project) && !direct[edge.ID] }), nil
}

// RestrictedMember reports whether login is a restricted member, for the router's routes beside
// the table, which resolve no viewer of the table's: the GitHub proxy refuses such a member.
func RestrictedMember(ctx context.Context, database *store.Store, login string) (bool, error) {
	kind, err := access.MemberKind(ctx, database.Pool, login)
	return kind == model.MemberRestricted, err
}

// check's (withinProjectScope, F0's R-35), and the credential's list decides it, with what its
func (s *server) holdToSight(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	held := s.holdToSightClass(route, next)
	if holdsEveryCaller(route) {
		return held
	}
	return func(w http.ResponseWriter, r *http.Request) {
		listed, scoped, err := s.CallerProject(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if scoped {
			r, viewer, resolved, err := s.RequestViewerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			if resolved {
				holdListedProject(r.Context(), viewer, listed)
			}
			next(w, r)
			return
		}
		held(w, r)
	}
}

func holdsEveryCaller(route core.ApiRoute) bool {
	return route.Method == http.MethodGet || route.Scope != core.ScopeProjectForAPI || route.Sight == core.SightOwnForAPI || route.Sight == core.SightDeploymentForAPI
}

func (s *server) holdToSightClass(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	switch route.Sight {
	case core.SightOwnForAPI, core.SightDeploymentForAPI:
		return next
	case core.SightFilteredForAPI:
		return s.carryViewer(next)
	case core.SightUntilPrivateForAPI:
		return s.holdUntilPrivate(name, s.RequestViewerOf, s.WriteAuthenticationError, next)
	case core.SightOpenOnlyForAPI:
		return s.HoldOpenViewer(name+" is served to no restricted member", next)
	case core.SightPathForAPI, core.SightProjectSettingsForAPI:
		if s.heldByTheHiddenTargetCheck(route) {
			// The hidden-target check outside (withinSeenTarget) holds the row this path names to
			return s.carryViewer(next)
		}
		read, addressed := s.SightOf(route.ProjectOf)
		if !addressed {
			return func(w http.ResponseWriter, r *http.Request) {
				s.WriteHandlerError(w, r, fmt.Errorf("%s is classed %s and its path names no row", name, core.SightPathForAPI))
			}
		}
		notFound, message := core.SightNotFound(route.ProjectOf, route.IDs)
		browserLate := core.CallerKindFactsOf(route.Caller.Kind).BrowserLate
		return func(w http.ResponseWriter, r *http.Request) {
			caller, human, _ := core.AdmittedCallerOf(r)
			if browserLate && human {
				next(w, r)
				return
			}
			r, viewer, resolved, err := s.RequestViewerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			if route.PrivacyStoresReach && s.PrivacyStoreOf(caller) != "" {
				next(w, r)
				return
			}
			if !resolved || access.SeesEveryRow(viewer) || route.AdminsReach && s.AdminReaches(r, viewer, r.PathValue("key")) ||
				route.AccessAccountsReach && core.ListsServiceAccount(caller, s.Deps.AccessAccounts) {
				next(w, r)
				return
			}
			found, sees, err := read(asof.WithoutCut(r.Context()), s.Deps.Store.Pool, r, viewer)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if !found && answersSideQuestion(route) {
				_, asked, err := s.sideQuestionWriter(r.Context(), r.PathValue("id"), viewer)
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				if asked {
					next(w, r)
					return
				}
			}
			if !found || !sees {
				core.WriteError(w, r, notFound, message)
				return
			}
			next(w, r)
		}
	}
	return next
}

func (s *server) carryViewer(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, _, _, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) holdUntilPrivate(what string, viewerOf func(*http.Request) (*http.Request, model.Viewer, bool, error),
	refuse func(http.ResponseWriter, *http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return core.HoldForFullMembers(what+" does not yet hold what it answers to the projects its caller sees, "+
		"so it answers no restricted member", viewerOf, refuse, next)
}

func (s *server) documentSocketViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if !judged || s.Deps.Store == nil {
		return r, model.Viewer{}, false, nil
	}
	epoch := s.SocketAccess.Epoch()
	r = core.RequestWithViewer(r, reader.actor)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		if ended := socketCheckEndOf(r); ended != nil && r.Context().Err() != nil {
			return r, model.Viewer{}, false, socketCheckRefusal(ended)
		}
		return r, model.Viewer{}, false, err
	}
	return r.WithContext(context.WithValue(r.Context(), liveSocketReadKey{}, core.LiveSocketRead{Epoch: epoch, Viewer: &viewer})), viewer, true, nil
}

func sightClassRefusals(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		_, addressed := core.SightStatements[route.ProjectOf]
		pathHeld := route.Sight == core.SightPathForAPI || route.Sight == core.SightProjectSettingsForAPI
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
		case addressed && (route.Sight == core.SightOwnForAPI || route.Sight == core.SightDeploymentForAPI):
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
